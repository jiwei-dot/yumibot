"""Loopback-only streaming ASR for the YumiBot gateway."""

import asyncio
import base64
import hashlib
import ipaddress
import json
import logging
import math
import os
import re
import signal
import struct
import time
import unicodedata
import uuid
import wave
from array import array
from collections import deque
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, replace
from http import HTTPStatus
from pathlib import Path

import numpy as np


SAMPLE_RATE = 16000
SPEAKER_MODEL = "3dspeaker_speech_eres2net_base_sv_zh-cn_3dspeaker_16k.onnx"
VAD_WINDOW = 512  # 32 ms at 16 kHz
GATE_PREROLL = SAMPLE_RATE // 5
GATE_VERIFY = SAMPLE_RATE * 8 // 10
FILLERS = {"嗯", "呃", "啊", "哦", "唉", "um", "uh"}
MAX_MESSAGE = 1024 * 1024
WS_GUID = b"258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
XOR_TABLE = [bytes(x ^ key for x in range(256)) for key in range(256)]


@dataclass(frozen=True)
class Config:
    model_dir: Path
    host: str = "127.0.0.1"
    port: int = 8095
    num_threads: int = 2
    max_sessions: int = 8
    rule1: float = 2.4
    rule2: float = 0.7
    rule3: float = 12.0
    vad_model: Path | None = None
    vad_threshold: float = 0.45
    min_speech_duration: float = 0.096
    min_silence_duration: float = 0.60
    max_speech_seconds: float = 12.0
    sense_voice_dir: Path | None = None
    final_num_threads: int | None = None
    debug_dir: Path | None = None
    debug_max_files: int = 30
    min_rms_dbfs: float = -55.0
    min_peak: float = 0.002
    streaming_partials: bool = True
    speaker_model: Path | None = None
    speaker_threshold: float = 0.26

    def __post_init__(self):
        if not ipaddress.ip_address(self.host).is_loopback:
            raise ValueError("ASR_LISTEN_HOST must be a loopback IP")
        if not 0 <= self.port <= 65535:
            raise ValueError("invalid ASR_LISTEN_PORT")
        if min(self.num_threads, self.max_sessions) < 1:
            raise ValueError("ASR_NUM_THREADS and ASR_MAX_CONCURRENT must be positive")
        durations = (self.rule1, self.rule2, self.rule3, self.min_speech_duration,
                     self.min_silence_duration, self.max_speech_seconds)
        if not all(math.isfinite(x) and x > 0 for x in durations):
            raise ValueError("endpoint durations must be positive and finite")
        if not 0 < self.vad_threshold < 1:
            raise ValueError("ASR_VAD_THRESHOLD must be between 0 and 1")
        if not math.isfinite(self.min_rms_dbfs) or self.min_rms_dbfs > 0:
            raise ValueError("ASR_MIN_RMS_DBFS must be finite and at most 0")
        if not 0 <= self.min_peak <= 1:
            raise ValueError("ASR_MIN_PEAK must be between 0 and 1")
        model = self.vad_model or self.model_dir / "silero_vad.onnx"
        if model == Path("off") or not model.is_file():
            model = None
        object.__setattr__(self, "vad_model", model)
        directory = self.sense_voice_dir or self.model_dir.parent / "sense-voice"
        if (directory == Path("off") or not (directory / "tokens.txt").is_file()
                or not any((directory / name).is_file() for name in ("model.int8.onnx", "model.onnx"))):
            directory = None
        object.__setattr__(self, "sense_voice_dir", directory)
        speaker = self.speaker_model or self.model_dir.parent / "speaker" / SPEAKER_MODEL
        if speaker == Path("off") or not speaker.is_file():
            speaker = None
        object.__setattr__(self, "speaker_model", speaker)
        if not 0 <= self.speaker_threshold <= 1:
            raise ValueError("ASR_SPEAKER_THRESHOLD must be between 0 and 1")
        if self.final_num_threads is None:
            object.__setattr__(self, "final_num_threads", max(2, self.num_threads))
        if self.final_num_threads < 1 or self.debug_max_files < 1:
            raise ValueError("ASR_FINAL_NUM_THREADS and ASR_DEBUG_MAX_FILES must be positive")

    @classmethod
    def from_env(cls):
        env = os.environ.get
        vad_model = env("ASR_VAD_MODEL", "").strip()
        sense_voice = env("ASR_SENSE_VOICE_DIR", "").strip()
        speaker = env("ASR_SPEAKER_MODEL", "").strip()
        debug = env("ASR_DEBUG_DIR", "").strip()
        threads = int(env("ASR_NUM_THREADS", cls.num_threads))
        partials = env("ASR_STREAMING_PARTIALS", "true").strip().lower()
        if partials not in ("true", "false", "1", "0"):
            raise ValueError("ASR_STREAMING_PARTIALS must be true or false")
        return cls(
            model_dir=Path(env("ASR_MODEL_DIR", "~/.local/share/yumibot/asr")).expanduser(),
            host=env("ASR_LISTEN_HOST", cls.host),
            port=int(env("ASR_LISTEN_PORT", cls.port)),
            num_threads=threads,
            max_sessions=int(env("ASR_MAX_CONCURRENT", cls.max_sessions)),
            rule1=float(env("ASR_RULE1_MIN_TRAILING_SILENCE", cls.rule1)),
            rule2=float(env("ASR_RULE2_MIN_TRAILING_SILENCE", cls.rule2)),
            rule3=float(env("ASR_RULE3_MIN_UTTERANCE_LENGTH", cls.rule3)),
            vad_model=Path(vad_model).expanduser() if vad_model else None,
            vad_threshold=float(env("ASR_VAD_THRESHOLD", cls.vad_threshold)),
            min_speech_duration=float(env("ASR_VAD_MIN_SPEECH_DURATION", cls.min_speech_duration)),
            min_silence_duration=float(env("ASR_SILENCE_ENDPOINT_SECONDS",
                                           env("ASR_VAD_MIN_SILENCE_DURATION", cls.min_silence_duration))),
            max_speech_seconds=float(env("ASR_MAX_SPEECH_SECONDS", cls.max_speech_seconds)),
            sense_voice_dir=Path(sense_voice).expanduser() if sense_voice else None,
            final_num_threads=int(env("ASR_FINAL_NUM_THREADS", max(2, threads))),
            debug_dir=Path(debug).expanduser() if debug else None,
            debug_max_files=int(env("ASR_DEBUG_MAX_FILES", cls.debug_max_files)),
            min_rms_dbfs=float(env("ASR_MIN_RMS_DBFS", cls.min_rms_dbfs)),
            min_peak=float(env("ASR_MIN_PEAK", cls.min_peak)),
            streaming_partials=partials in ("true", "1"),
            speaker_model=Path(speaker).expanduser() if speaker else None,
            speaker_threshold=float(env("ASR_SPEAKER_THRESHOLD", cls.speaker_threshold)),
        )


def model_files(directory):
    def find(*patterns):
        for pattern in patterns:
            for path in sorted(directory.glob(pattern)):
                if path.is_file():
                    return str(path)
        raise FileNotFoundError(f"Missing {patterns[-1]} in {directory}")

    return {
        "tokens": find("tokens.txt"),
        **{name: find(f"{name}*.int8.onnx", f"{name}*.onnx")
           for name in ("encoder", "decoder", "joiner")},
    }


def load_recognizer(config):
    import sherpa_onnx

    return sherpa_onnx.OnlineRecognizer.from_transducer(
        **model_files(config.model_dir),
        provider="cpu",
        num_threads=config.num_threads,
        sample_rate=SAMPLE_RATE,
        enable_endpoint_detection=True,
        rule1_min_trailing_silence=config.rule1,
        rule2_min_trailing_silence=config.rule2,
        rule3_min_utterance_length=config.rule3,
    )


def load_sense_voice(config):
    directory = config.sense_voice_dir
    if directory is None:
        return None
    import sherpa_onnx

    model = directory / "model.int8.onnx"
    if not model.is_file():
        model = directory / "model.onnx"
    return sherpa_onnx.OfflineRecognizer.from_sense_voice(
        model=str(model), tokens=str(directory / "tokens.txt"), language="auto",
        use_itn=True, num_threads=config.final_num_threads, provider="cpu",
    )


def load_speaker(config):
    if config.speaker_model is None:
        return None
    import sherpa_onnx

    return sherpa_onnx.SpeakerEmbeddingExtractor(sherpa_onnx.SpeakerEmbeddingExtractorConfig(
        model=str(config.speaker_model), num_threads=2, provider="cpu"))


def normalized_embedding(values):
    vector = np.asarray(values, dtype=np.float64)
    norm = np.linalg.norm(vector)
    if vector.ndim != 1 or not np.isfinite(norm) or norm == 0:
        raise ValueError("invalid speaker embedding")
    return (vector / norm).astype(np.float32)


def extract_speaker(extractor, audio, rate):
    stream = extractor.create_stream()
    stream.accept_waveform(rate, audio)
    stream.input_finished()
    if not extractor.is_ready(stream):
        raise ValueError("insufficient speech")
    return normalized_embedding(extractor.compute(stream))


def load_vad(config):
    if config.vad_model is None:
        return None
    import sherpa_onnx

    model = sherpa_onnx.VadModelConfig(
        silero_vad=sherpa_onnx.SileroVadModelConfig(
            model=str(config.vad_model), threshold=config.vad_threshold,
            min_silence_duration=config.min_silence_duration,
            min_speech_duration=config.min_speech_duration, window_size=VAD_WINDOW,
        ),
        sample_rate=SAMPLE_RATE, num_threads=1, provider="cpu",
    )
    return sherpa_onnx.VoiceActivityDetector(model)


class WebSocketError(Exception):
    def __init__(self, code):
        self.code = code


BRANDS = {"github": "GitHub", "chrome": "Chrome", "excel": "Excel", "pdf": "PDF", "b站": "B站"}
BRAND_PATTERN = re.compile(r"(?<![a-z0-9_])(?:git *hub|chrome|excel|p *d *f|b *站)(?![a-z0-9_])",
                           re.IGNORECASE | re.ASCII)
SENSE_VOICE_TAG = re.compile(r"<\|([^|<>]*)\|>")
NONSPEECH_EVENTS = {"nospeech", "bgm", "noise", "applause", "laughter"}


def nonspeech_event(result):
    # sherpa-onnx can return the language and event tags separately from text.
    tags = {tag.casefold() for tag in SENSE_VOICE_TAG.findall(result.text)}
    for field in ("lang", "event"):
        value = (getattr(result, field, "") or "").casefold()
        tags.update(SENSE_VOICE_TAG.findall(value) or [value])
    return "speech" not in tags and bool(tags & NONSPEECH_EVENTS)


def normalize_sense_voice(text):
    text = SENSE_VOICE_TAG.sub("", text).strip()
    return BRAND_PATTERN.sub(lambda m: BRANDS[m[0].replace(" ", "").lower()], text)


def near_silence(audio, min_rms_dbfs, min_peak):
    power = float(np.mean(np.square(audio), dtype=np.float64))
    rms_dbfs = 10 * math.log10(power) if power else -math.inf
    peak = float(np.max(np.abs(audio)))
    return rms_dbfs < min_rms_dbfs or peak < min_peak


class DebugRing:
    """Only called by the serialized final worker. Never expose text in errors."""

    def __init__(self, directory, max_files):
        self.directory = directory
        self.max_files = max_files
        self.seq = 0

    def save(self, audio, rate, metadata):
        self.seq += 1
        timestamp = time.time_ns()
        stem = self.directory / f"{timestamp}_{self.seq:08d}"
        created = []
        try:
            self.directory.mkdir(mode=0o700, parents=True, exist_ok=True)
            # Never change permissions on an existing shared directory.
            if self.directory.stat().st_mode & 0o077:
                return
            if rate != SAMPLE_RATE:
                positions = np.arange(round(len(audio) * SAMPLE_RATE / rate)) * rate / SAMPLE_RATE
                audio = np.interp(positions, np.arange(len(audio)), audio)
            pcm = (audio * 32768).clip(-32768, 32767).astype("<i2")
            with stem.with_suffix(".wav").open("xb") as output:
                created.append(Path(output.name))
                with wave.open(output, "wb") as wav:
                    wav.setparams((1, 2, SAMPLE_RATE, 0, "NONE", "not compressed"))
                    wav.writeframes(pcm.tobytes())
            with stem.with_suffix(".json").open("x", encoding="utf-8") as output:
                created.append(Path(output.name))
                json.dump(dict(timestamp=timestamp, **metadata), output, ensure_ascii=False)
            self.prune()
        except Exception:
            for path in created:
                try:
                    path.unlink(missing_ok=True)
                except OSError:
                    pass

    def prune(self):
        # Limit bytes as well as count for a run of long utterances.
        stems = {path.stem for path in self.directory.iterdir()
                 if re.fullmatch(r"[0-9]{19}_[0-9]{8,}\.(wav|json)", path.name)}
        total = 0
        for index, stem in enumerate(sorted(stems, reverse=True)):
            pair = [self.directory / (stem + suffix) for suffix in (".wav", ".json")]
            total += sum(path.stat().st_size for path in pair if path.exists())
            if index >= self.max_files or total >= 10_000_000:
                for path in pair:
                    path.unlink(missing_ok=True)


@dataclass
class Final:
    """Snapshot of one endpoint. No mutable Session state crosses to the final worker."""

    event: dict
    audio: np.ndarray
    rate: int
    session_id: str
    mode: str
    reason: str
    audio_ms: int
    speech_ms: int
    vad_windows: int
    decode_ms: int
    zipformer_used: bool
    notify: bool
    enrolling: bool
    speaker_embedding: np.ndarray | None
    speaker_threshold: float
    enrollment_id: int = 0

    def enroll(self, speaker, min_rms_dbfs, min_peak):
        # Silero includes its trailing silence in the active duration. Count
        # voiced 10 ms frames so padding a short command cannot enroll it.
        width = self.rate // 100
        frames = self.audio[:self.audio.size // width * width].reshape(-1, width)
        power = np.mean(np.square(frames), axis=1, dtype=np.float64)
        speech_ms = min(self.speech_ms, 10 * int(np.count_nonzero(power >= 10 ** (min_rms_dbfs / 10))))
        if speech_ms < 1200 or near_silence(self.audio, min_rms_dbfs, min_peak):
            return {"type": "speaker_enrolled", "ok": False, "reason": "too_short"}
        try:
            vector = extract_speaker(speaker, self.audio, self.rate)
        except Exception:
            return {"type": "speaker_enrolled", "ok": False, "reason": "extraction_failed"}
        return {"type": "speaker_enrolled", "ok": True, "embedding": vector.tolist(),
                "speech_ms": speech_ms}

    def resolve(self, recognizer=None, debug=None, min_rms_dbfs=Config.min_rms_dbfs,
                min_peak=Config.min_peak, speaker=None):
        if self.enrolling:
            result = self.enroll(speaker, min_rms_dbfs, min_peak)
            if self.enrollment_id:
                result["enrollment_id"] = self.enrollment_id
            return result
        text = zipformer_text = self.event["text"]
        engine = "zipformer" if self.zipformer_used else "none"
        final_ms = 0
        locked = self.speaker_embedding is not None
        score_log = ""
        reject = ""
        if (recognizer is not None or locked) and self.audio.size:
            if near_silence(self.audio, min_rms_dbfs, min_peak):
                reject = "silence_rejected"
            elif locked:
                threshold = self.speaker_threshold
                if self.speech_ms < 1500:
                    threshold = max(0.20, threshold - 0.06)
                try:
                    vector = extract_speaker(speaker, self.audio, self.rate)
                    cosine = np.dot(vector, self.speaker_embedding)
                    if cosine < np.float32(threshold):
                        reject = "speaker_rejected"
                        score_log = f" speaker_cos={cosine:.3f}"
                except Exception:
                    # Never fall back to an unverified Zipformer result.
                    reject = "speaker_error"
        if reject:
            text, self.reason, engine = "", reject, "none"
        elif recognizer is not None and self.audio.size:
            started = time.perf_counter_ns()
            try:
                stream = recognizer.create_stream()
                stream.accept_waveform(self.rate, self.audio)
                recognizer.decode_stream(stream)
                result = stream.result
                if nonspeech_event(result):
                    text, self.reason = "", "nonspeech_event"
                else:
                    text = normalize_sense_voice(result.text)
                engine = "sense_voice"
            except Exception:
                logging.warning("SenseVoice decode failed")
            final_ms = (time.perf_counter_ns() - started) // 1_000_000
        if text:
            token = "".join(c for c in text if not unicodedata.category(c).startswith("P")).strip()
            if not token or (self.speech_ms < 800 and token.casefold() in FILLERS):
                text, self.reason = "", "filler_filtered"
        logging.info("session_id=%s mode=%s audio_ms=%d speech_ms=%d vad_windows=%d "
                     "chars=%d empty=%s reason=%s%s engine=%s final_ms=%d decode_ms=%d",
                     self.session_id, self.mode, self.audio_ms, self.speech_ms, self.vad_windows,
                     len(text), not text, self.reason, score_log, engine, final_ms, self.decode_ms)
        if not locked and debug is not None and self.audio.size and (
                text or self.vad_windows or self.reason in ("silence_rejected", "nonspeech_event")):
            debug.save(self.audio, self.rate, dict(
                mode=self.mode, reason=self.reason, audio_ms=self.audio_ms, speech_ms=self.speech_ms,
                decode_ms=self.decode_ms, final_ms=final_ms, zipformer_text=zipformer_text,
                final_text=text, empty=not text,
            ))
        if not text and not self.notify and not reject:
            return None
        self.event["text"] = text
        if not text:
            self.event["empty"] = True
        return self.event


@dataclass
class GateCheck:
    """A bounded snapshot for the same serialized extractor used by enrollment."""

    event: dict
    audio: np.ndarray
    reference: np.ndarray
    threshold: float

    def resolve(self, speaker):
        try:
            if not self.audio.size:
                raise ValueError("no voiced samples")
            vector = extract_speaker(speaker, self.audio, SAMPLE_RATE)
            if np.dot(vector, self.reference) >= np.float32(self.threshold):
                return self.event
        except Exception:
            pass  # A missing model or failed extraction must never unlock speech.
        return {"type": "speech_gate", "state": "rejected",
                "utterance_id": self.event["utterance_id"], "segment_id": self.event["segment_id"]}


class Session:
    """One connection's live state, owned by the streaming worker."""

    def __init__(self, recognizer, vad=None, max_speech_seconds=12.0, capture=False,
                 speaker_dim=None, speaker_threshold=Config.speaker_threshold,
                 enrollment_vad_factory=None, silence_ms=Config.min_silence_duration * 1000,
                 min_rms_dbfs=Config.min_rms_dbfs, min_peak=Config.min_peak):
        self.speaker_dim = speaker_dim
        self.default_threshold = self.speaker_threshold = speaker_threshold
        self.speaker_embedding = None
        self.enrolling = False
        self.capture = capture
        self.recognizer = recognizer
        self.vad = self.normal_vad = vad
        self.enrollment_vad_factory = enrollment_vad_factory
        self.enrollment_vad = None
        self.enrollment_id = 0
        self.silence_ms = silence_ms
        self.min_rms_dbfs, self.min_peak = min_rms_dbfs, min_peak
        self.max_speech_seconds = max_speech_seconds
        self.session_id = uuid.uuid4().hex
        self.preroll = deque(maxlen=12)
        self.rate = SAMPLE_RATE
        self.received = 0  # Real PCM only, monotonically increasing across endpoints.
        self.gate_mode = False
        self.enrollment_unavailable = False
        self.segment_id = 0
        self.restart()

    def restart(self, utterance_id="", mode=""):
        self.awaiting_speaker = False
        self.utterance_id = utterance_id
        self.mode = "continuous" if not utterance_id or mode == "continuous" else "single"
        self.vad = self.enrollment_vad if self.enrolling and self.enrollment_vad is not None else self.normal_vad
        self.gated = self.vad is not None and self.rate == SAMPLE_RATE
        self.limit = max(1, round(self.max_speech_seconds * self.rate))
        self.pending = np.zeros(0, dtype=np.float32)
        self.new_segment(self.received)

    def new_segment(self, cursor):
        # Keep the connection, detector and incomplete next window across endpoints.
        if self.vad is not None:
            self.vad.reset()
        self.preroll.clear()
        self.start_sample = cursor
        self.active_start = self.last_voice = None
        self.speech_samples = self.vad_windows = self.decode_ns = 0
        self.stream = None
        self.partial = ""
        self.utterance_audio = array("f")
        self.gate_through = None

    def process(self, opcode, data):
        if opcode == 2:
            if self.utterance_id is None or self.awaiting_speaker:
                if self.gate_mode:
                    self.received += len(data) // 2  # Keep offsets aligned while saving enrollment.
                return []  # PCM already in flight when a single utterance ended.
            samples = np.frombuffer(data, dtype="<i2").astype(np.float32) / 32768.0
            base = cursor = self.received
            self.received += samples.size
            if self.gated:
                return self.gate(samples)
            events = []
            while cursor < self.received and self.utterance_id is not None and not self.awaiting_speaker:
                end = min(self.received, self.start_sample + self.limit)
                if self.enrolling:
                    # Without Silero, check the same 10 ms frames used by Final.enroll.
                    width = self.rate // 100
                    end = min(end, cursor + width - (cursor - self.start_sample) % width)
                self.speech_samples += end - cursor
                chunk = samples[cursor - base:end - base]
                events.extend(self.decode(chunk, end))
                cursor = end
            return events

        try:
            command = json.loads(data.decode("utf-8"))
        except UnicodeDecodeError:
            raise WebSocketError(1007) from None
        except (ValueError, RecursionError):
            raise WebSocketError(1008) from None
        if not isinstance(command, dict):
            raise WebSocketError(1008)
        kind = command.get("type")
        if kind == "speaker_clear":
            kind, command["enabled"] = "set_speaker", False
        elif kind == "speaker_set":
            kind = "set_speaker"
        elif kind == "enroll_start":
            kind = "enroll_speaker"
        elif kind == "enroll_cancel":
            kind = "cancel_enroll"
        utterance_id = command.get("utterance_id", "")
        if (not isinstance(utterance_id, str) or len(utterance_id) > 128
                or any("\ud800" <= c <= "\udfff" for c in utterance_id)):
            raise WebSocketError(1008)
        if kind == "set_speaker":
            enabled = command.get("enabled", True)
            values = command.get("embedding", [])
            threshold = command.get("threshold", self.default_threshold)
            if (type(enabled) is not bool or type(threshold) not in (int, float)
                    or not 0 <= threshold <= 1 or not isinstance(values, list)):
                raise WebSocketError(1008)
            vector = None
            if enabled and values:
                if (not 1 <= len(values) <= 1024
                        or self.speaker_dim is not None and len(values) != self.speaker_dim
                        or any(type(x) not in (int, float) for x in values)):
                    raise WebSocketError(1008)
                try:
                    vector = normalized_embedding(values)
                except (ValueError, OverflowError):
                    raise WebSocketError(1008) from None
            # Discard a canceled calibration or a partially decoded utterance
            # from the old policy. A missing extractor fails closed on resolve.
            self.speaker_embedding, self.speaker_threshold = vector, threshold
            self.enrollment_unavailable = False
            self.enrolling = False
            self.restart(self.utterance_id, self.mode)
            return []
        if kind == "cancel_enroll":
            if self.enrolling or (self.enrollment_unavailable and self.gate_mode):
                self.enrolling = False
                self.restart(self.utterance_id, self.mode)
            self.enrollment_unavailable = False
            return []
        if kind == "enroll_speaker":
            if self.speaker_dim is None:
                self.enrollment_unavailable = True
                if self.gate_mode:
                    self.restart(self.utterance_id, self.mode)
                return [{"type": "speaker_enrolled", "ok": False, "reason": "unavailable"}]
            attempt = command.get("enrollment_id", 0)
            if type(attempt) is not int or not 0 <= attempt < 2**64:
                raise WebSocketError(1008)
            if self.normal_vad is not None and self.enrollment_vad is None and self.enrollment_vad_factory:
                self.enrollment_vad = self.enrollment_vad_factory(max(self.silence_ms, 1000) / 1000)
            self.enrolling, self.enrollment_id = True, attempt
            self.restart(self.utterance_id, self.mode)
            return []
        if kind in ("start", "audio_start"):
            rate = command.get("sample_rate", SAMPLE_RATE)
            if type(rate) is not int or not 8000 <= rate <= 48000:
                raise WebSocketError(1008)
            mode = command.get("mode", "")
            if mode not in ("", "single", "continuous"):
                raise WebSocketError(1008)
            self.gate_mode = command.get("gate", False)
            if type(self.gate_mode) is not bool:
                raise WebSocketError(1008)
            if self.gate_mode:
                if rate != SAMPLE_RATE or not utterance_id or self.normal_vad is None:
                    raise WebSocketError(1008)
                self.received = self.segment_id = 0
                mode = mode or "continuous"
            self.rate = rate
            self.restart(utterance_id, mode)
            return []
        if kind not in ("reset", "commit", "audio_commit"):
            raise WebSocketError(1008)
        if utterance_id and utterance_id != self.utterance_id:
            return []  # A stale command must never flush or discard newer audio.
        if kind == "reset":
            self.enrolling = False
            self.enrollment_unavailable = False
            self.gate_mode = False
            self.restart()
            return []
        if self.utterance_id is None or self.awaiting_speaker:
            return []
        return self.commit()

    def commit(self):
        events = []
        if self.gated and self.pending.size:
            tail = np.zeros(VAD_WINDOW, dtype=np.float32)
            tail_size = self.pending.size
            tail[:tail_size] = self.pending
            self.pending = np.zeros(0, dtype=np.float32)
            events = self.window(tail, self.received, tail_size)
            if events and isinstance(events[-1], Final):
                return events
        if self.gate_mode and not self.enrolling:
            if self.utterance_id is not None:
                events.extend(self.close_gate(self.received))
            return events
        if self.gated and self.active_start is None:
            return [self.finish("", "commit", self.received)]
        return events + self.decode(None, self.received)

    def gate(self, samples):
        if self.pending.size:
            samples = np.concatenate((self.pending, samples))
        end = samples.size - samples.size % VAD_WINDOW
        self.pending = samples[end:].copy()
        events = []
        for offset in range(0, end, VAD_WINDOW):
            cursor = self.received - samples.size + offset + VAD_WINDOW
            events.extend(self.window(samples[offset:offset + VAD_WINDOW], cursor, VAD_WINDOW))
            if self.utterance_id is None or self.awaiting_speaker:
                break
        return events

    def window(self, window, cursor, size):
        self.vad_windows += 1
        self.vad.accept_waveform(window)
        while not self.vad.empty():
            self.vad.pop()
        if self.gate_mode and not self.enrolling:
            return self.gate_window(window[:size], cursor)
        events = []
        if self.vad.is_speech_detected():
            if self.active_start is None:
                self.active_start = cursor - size
                if self.gate_mode:  # Calibration still uses the longer enrollment VAD.
                    events.extend(self.gate_candidate())
                    events.append(self.gate_event("rejected"))
                if self.recognizer is None and not self.enrolling:
                    event = {"type": "vad", "speech": True}
                    if self.utterance_id:
                        event["utterance_id"] = self.utterance_id
                    events.append(event)
            self.speech_samples += size
            if self.preroll:
                window = np.concatenate((*self.preroll, window[:size]))
                self.preroll.clear()
            else:
                window = window[:size]
        elif self.active_start is None:
            self.preroll.append(window)
            if self.mode == "continuous" and cursor - self.start_sample >= 2 * self.rate:
                self.snapshot("", "vad_rejected", cursor).resolve()
                # A periodic idle diagnostic must not cut off a word onset.
                self.start_sample = cursor
                self.vad_windows = 0
            return []
        else:
            # Silero already waited for min_silence_duration.
            return self.decode(window[:size], cursor, "silence")
        return events + self.decode(window, cursor)

    def gate_event(self, state, **fields):
        return dict(type="speech_gate", state=state, utterance_id=self.utterance_id,
                    segment_id=self.segment_id, **fields)

    def gate_unavailable(self):
        return self.enrollment_unavailable or (self.speaker_embedding is not None and self.speaker_dim is None)

    def gate_candidate(self):
        self.segment_id += 1
        self.gate_start = max(self.start_sample, self.active_start - GATE_PREROLL)
        return [self.gate_event("candidate", start_sample=self.gate_start)]

    def gate_progress(self, cursor, verify=False):
        if self.gate_through is None:
            event = self.gate_event("open", start_sample=self.gate_start, through_sample=cursor)
        else:
            event = self.gate_event("advance", through_sample=cursor)
        self.gate_through = cursor
        if not verify:
            return event
        audio = np.frombuffer(self.utterance_audio, dtype=np.float32)
        self.utterance_audio = array("f")
        return GateCheck(event, audio, self.speaker_embedding, self.speaker_threshold)

    def gate_window(self, samples, cursor):
        if not self.vad.is_speech_detected():
            return self.close_gate(cursor) if self.active_start is not None else []
        events = []
        locked = self.speaker_embedding is not None
        unavailable = self.gate_unavailable()
        if self.active_start is None:
            self.active_start = cursor - samples.size
            events.extend(self.gate_candidate())
            if unavailable:
                events.append(self.gate_event("rejected"))
        if unavailable:
            return events
        if locked and not near_silence(samples, self.min_rms_dbfs, self.min_peak):
            # Silero stays active through trailing silence. Don't count that
            # silence toward the initial or rolling 800 ms verification.
            self.utterance_audio.frombytes(samples.view(np.uint8))
        if len(self.utterance_audio) >= GATE_VERIFY:
            events.append(self.gate_progress(cursor, verify=True))
        elif self.gate_through is None:
            if not locked:
                events.append(self.gate_progress(cursor))
        elif cursor - self.gate_through >= 3 * VAD_WINDOW:
            events.append(self.gate_progress(cursor))
        return events

    def close_gate(self, cursor):
        events = []
        if self.active_start is not None and not self.gate_unavailable():
            if self.gate_through is None:
                # Short command. Verify before releasing even the pre-roll.
                events.append(self.gate_progress(cursor, verify=True))
            events.append(self.gate_event("closed", end_sample=cursor))
        if self.mode == "single":
            self.utterance_id = None
        self.new_segment(cursor)
        return events

    def transcript(self, text, final):
        event = {"type": "transcript", "text": text, "final": final}
        if self.utterance_id:
            event["utterance_id"] = self.utterance_id
        return event

    def snapshot(self, text, reason, cursor):
        return Final(
            event=self.transcript(text, True),
            audio=np.frombuffer(self.utterance_audio, dtype=np.float32),
            rate=self.rate, session_id=self.session_id, mode=self.mode, reason=reason,
            audio_ms=(cursor - self.start_sample) * 1000 // self.rate,
            speech_ms=self.speech_samples * 1000 // self.rate,
            vad_windows=self.vad_windows, decode_ms=self.decode_ns // 1_000_000,
            zipformer_used=self.stream is not None,
            enrolling=self.enrolling and reason != "vad_rejected", enrollment_id=self.enrollment_id,
            speaker_embedding=self.speaker_embedding, speaker_threshold=self.speaker_threshold,
            # With no VAD, Zipformer may endpoint repeatedly on pure silence.
            notify=bool(self.gated or self.mode == "single" or reason == "commit" or text or self.partial),
        )

    def finish(self, text, reason, cursor):
        event = self.snapshot(text, reason, cursor)
        # The final worker and gateway are asynchronous. Never decode trailing
        # calibration audio under the old policy while the reference is saved.
        # Stay in enrollment across starts until the Hub retries, cancels or sets the lock.
        self.awaiting_speaker = self.enrolling
        if self.mode == "single":
            self.utterance_id = None
        self.new_segment(cursor)
        return event

    def decode(self, samples, cursor, reason=""):
        start = self.active_start if self.gated else self.start_sample
        if samples is not None and (self.capture or self.enrolling or self.speaker_embedding is not None):
            self.utterance_audio.frombytes(samples.view(np.uint8))
            # Age out pre-roll first as speech reaches the duration limit.
            if len(self.utterance_audio) > self.limit:
                del self.utterance_audio[:-self.limit]
        if samples is None:
            reason = "commit"
        elif cursor - start >= self.limit:
            reason = "max_len"
        # Enrollment needs only the waveform. Zipformer's shorter endpoint must
        # never cut across Silero's longer enrollment pause.
        if self.enrolling and not self.gated and not reason:
            if not near_silence(samples, self.min_rms_dbfs, self.min_peak):
                self.last_voice = cursor
            elif self.last_voice is not None and cursor - self.last_voice >= self.rate * max(self.silence_ms, 1000) / 1000:
                reason = "silence"
        if self.enrolling or self.recognizer is None:
            return [self.finish("", reason, cursor)] if reason else []
        started = time.perf_counter_ns()
        if self.stream is None:
            self.stream = self.recognizer.create_stream()
        rec, stream = self.recognizer, self.stream
        if reason:
            pad = np.zeros(round(self.rate * 0.4), dtype=np.float32)
            samples = pad if samples is None else np.concatenate((samples, pad))
        stream.accept_waveform(self.rate, samples)
        if reason:
            stream.input_finished()
        events = []
        while rec.is_ready(stream):
            rec.decode_stream(stream)
            if reason:
                continue
            if rec.is_endpoint(stream):
                reason = "endpoint"
                break
            text = rec.get_result(stream).strip()
            if text and text != self.partial and self.speaker_embedding is None:
                events.append(self.transcript(text, False))
            self.partial = text
        self.decode_ns += time.perf_counter_ns() - started
        if reason:
            text = rec.get_result(stream).strip()
            events.append(self.finish(text, reason, cursor))
        return events


async def send_frame(writer, opcode, data):
    size = len(data)
    if size < 126:
        length = bytes([size])
    elif size <= 65535:
        length = struct.pack("!BH", 126, size)
    else:
        length = struct.pack("!BQ", 127, size)
    writer.write(bytes([0x80 | opcode]) + length + data)
    await writer.drain()


async def read_frame(reader, remaining):
    first, second = await reader.readexactly(2)
    fin, opcode, size = bool(first & 0x80), first & 15, second & 127
    if first & 0x70 or not second & 0x80 or opcode not in (0, 1, 2, 8, 9, 10):
        raise WebSocketError(1002)
    if opcode >= 8 and (not fin or size > 125):
        raise WebSocketError(1002)
    if size in (126, 127):
        width = 2 if size == 126 else 8
        size = int.from_bytes(await reader.readexactly(width), "big")
        if size < (126 if width == 2 else 65536) or size >= 1 << 63:
            raise WebSocketError(1002)
    if opcode < 8 and size > remaining:
        raise WebSocketError(1009)
    mask = await reader.readexactly(4)
    data = bytearray(await reader.readexactly(size))
    for i, key in enumerate(mask):
        data[i::4] = data[i::4].translate(XOR_TABLE[key])
    return fin, opcode, data


def validate_close(data):
    if not data:
        return
    if len(data) == 1:
        raise WebSocketError(1002)
    code = int.from_bytes(data[:2], "big")
    if not (1000 <= code <= 1014 and code not in (1004, 1005, 1006)
            or 3000 <= code <= 4999):
        raise WebSocketError(1002)
    try:
        data[2:].decode("utf-8")
    except UnicodeDecodeError:
        raise WebSocketError(1007) from None


async def messages(reader):
    kind = None
    buf = bytearray()
    while True:
        fin, opcode, data = await read_frame(reader, MAX_MESSAGE - len(buf))
        if opcode == 8:
            validate_close(data)
            yield opcode, data
            return
        if opcode == 9:
            yield opcode, data
            continue
        if opcode == 10:
            continue
        if opcode == 0:
            if kind is None:
                raise WebSocketError(1002)
        elif kind is not None:
            raise WebSocketError(1002)
        else:
            kind = opcode
        buf.extend(data)
        if fin:
            if kind == 2:
                if len(buf) % 2:
                    raise WebSocketError(1007)
                # Bound each turn on the shared worker even for large PCM uploads.
                for offset in range(0, len(buf), 8192):
                    yield kind, memoryview(buf)[offset:offset + 8192]
            else:
                yield kind, buf
            kind, buf = None, bytearray()


async def http_reply(writer, status, body=None, extra=""):
    data = json.dumps(body).encode() if body is not None else b""
    writer.write((
        f"HTTP/1.1 {status} {HTTPStatus(status).phrase}\r\n"
        f"Connection: close\r\nContent-Type: application/json\r\n"
        f"Content-Length: {len(data)}\r\n{extra}\r\n"
    ).encode() + data)
    await writer.drain()


def parse_request(raw):
    lines = raw[:-4].decode("ascii").split("\r\n")
    method, path, version = lines[0].split()
    headers = {}
    for line in lines[1:]:
        name, value = line.split(":", 1)
        name = name.lower()
        if name in headers:
            value = headers[name] + "," + value
        headers[name] = value.strip()
    if method != "GET" or version != "HTTP/1.1" or not headers.get("host"):
        raise ValueError("invalid HTTP request")
    return path.partition("?")[0], headers


def accept_key(headers):
    connection = headers.get("connection", "").lower().split(",")
    if "upgrade" not in map(str.strip, connection) or headers.get("upgrade", "").lower() != "websocket":
        raise ValueError("invalid upgrade")
    key = headers.get("sec-websocket-key", "").encode()
    if len(base64.b64decode(key, validate=True)) != 16:
        raise ValueError("invalid nonce")
    return base64.b64encode(hashlib.sha1(key + WS_GUID).digest())


class ASRServer:
    def __init__(self, config, recognizer_factory=load_recognizer, vad_factory=load_vad,
                 sense_voice_factory=load_sense_voice, speaker_factory=load_speaker):
        self.config = config
        self.vad_factory = vad_factory
        self.sense_voice = sense_voice_factory(config)
        self.speaker = speaker_factory(config)
        streaming = config.streaming_partials or self.sense_voice is None
        self.recognizer = recognizer_factory(config) if streaming else None
        self.debug = DebugRing(config.debug_dir, config.debug_max_files) if config.debug_dir else None
        # Serialize native operations across streams without blocking HTTP or
        # WebSocket I/O. ONNX itself uses config.num_threads for CPU inference.
        self.worker = ThreadPoolExecutor(max_workers=1)
        self.final_executor = ThreadPoolExecutor(max_workers=1)
        self.clients = set()
        self.active = 0

    async def start(self):
        self.listener = await asyncio.start_server(
            self.handle, self.config.host, self.config.port, limit=16384, start_serving=False
        )
        await self.listener.start_serving()
        return self.listener.sockets[0].getsockname()

    async def close(self):
        self.listener.close()
        clients = list(self.clients)
        for task in clients:
            task.cancel()
        await asyncio.gather(*clients, return_exceptions=True)
        await self.listener.wait_closed()
        self.worker.shutdown(cancel_futures=True)
        self.final_executor.shutdown(cancel_futures=True)

    async def handle(self, reader, writer):
        task = asyncio.current_task()
        self.clients.add(task)
        try:
            if self.listener.is_serving():
                await self.request(reader, writer)
        except (asyncio.IncompleteReadError, ConnectionError, TimeoutError):
            pass
        finally:
            writer.close()
            try:
                async with asyncio.timeout(2):
                    await writer.wait_closed()
            except (ConnectionError, TimeoutError):
                writer.transport.abort()
            finally:
                self.clients.discard(task)

    async def request(self, reader, writer):
        try:
            async with asyncio.timeout(5):
                raw = await reader.readuntil(b"\r\n\r\n")
            path, headers = parse_request(raw)
        except (ValueError, asyncio.LimitOverrunError):
            return await http_reply(writer, 400)
        if path == "/health":
            return await http_reply(writer, 200, {
                "status": "ok",
                "model_dir": str(self.config.model_dir),
                "active_sessions": self.active,
                "max_sessions": self.config.max_sessions,
                "sense_voice_enabled": self.sense_voice is not None,
                "speaker_enabled": self.speaker is not None,
                "streaming_partials": self.recognizer is not None,
                "min_rms_dbfs": self.config.min_rms_dbfs,
            })
        if path != "/ws/asr":
            return await http_reply(writer, 404)
        try:
            key = accept_key(headers)
        except ValueError:
            return await http_reply(writer, 400)
        if headers.get("sec-websocket-version") != "13":
            return await http_reply(writer, 426, extra="Sec-WebSocket-Version: 13\r\n")
        if self.active >= self.config.max_sessions:
            return await http_reply(writer, 503)

        self.active += 1
        try:
            writer.write(b"HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\n"
                         b"Connection: Upgrade\r\nSec-WebSocket-Accept: " + key + b"\r\n\r\n")
            await writer.drain()
            await self.websocket(reader, writer, headers.get("x-asr-capabilities") == "1")
        except WebSocketError as exc:
            await send_frame(writer, 8, struct.pack("!H", exc.code))
        except asyncio.CancelledError:
            if self.listener.is_serving():
                raise
            writer.write(struct.pack("!BBH", 0x88, 2, 1001))  # Going Away
        finally:
            self.active -= 1

    def new_session(self):
        return Session(self.recognizer, self.vad_factory(self.config), self.config.max_speech_seconds,
                       capture=self.sense_voice is not None or self.debug is not None,
                       speaker_dim=self.speaker.dim if self.speaker is not None else None,
                       speaker_threshold=self.config.speaker_threshold,
                       enrollment_vad_factory=lambda seconds: self.vad_factory(
                           replace(self.config, min_silence_duration=seconds)),
                       silence_ms=self.config.min_silence_duration * 1000,
                       min_rms_dbfs=self.config.min_rms_dbfs, min_peak=self.config.min_peak)

    async def send_results(self, writer, outbox):
        run = asyncio.get_running_loop().run_in_executor
        rejected = False
        while True:
            opcode, payload = await outbox.get()
            if opcode != 1:
                await send_frame(writer, opcode, payload)
                if opcode == 8:
                    return
                continue
            if isinstance(payload, Final):
                payload = await run(self.final_executor, payload.resolve, self.sense_voice, self.debug,
                                    self.config.min_rms_dbfs, self.config.min_peak, self.speaker)
            elif isinstance(payload, GateCheck):
                if rejected:
                    continue
                payload = await run(self.final_executor, payload.resolve, self.speaker)
            if payload is not None and payload.get("type") == "speech_gate":
                # The streaming worker may already have queued progress while
                # verification ran. A rejection retires this entire segment.
                if payload["state"] == "candidate":
                    rejected = False
                elif rejected:
                    continue
                elif payload["state"] == "rejected":
                    rejected = True
            if payload is not None:
                await send_frame(writer, 1, json.dumps(payload, ensure_ascii=False).encode())

    async def websocket(self, reader, writer, capabilities):
        run = asyncio.get_running_loop().run_in_executor
        session = await run(self.worker, self.new_session)
        # Order finals and subsequent partials without waiting on offline
        # inference in the PCM reader. Bound backpressure per connection.
        outbox = asyncio.Queue(maxsize=16)
        # Legacy loopback clients expect the first data frame to be a transcript.
        if capabilities:
            await outbox.put((1, {"type": "capabilities", "gate_v1": True,
                                  "speaker_available": self.speaker is not None}))
        try:
            async with asyncio.TaskGroup() as group:
                group.create_task(self.send_results(writer, outbox))
                async for opcode, data in messages(reader):
                    if opcode in (8, 9):
                        await outbox.put((8 if opcode == 8 else 10, data))
                        continue
                    for payload in await run(self.worker, session.process, opcode, data):
                        await outbox.put((1, payload))
        except* (WebSocketError, asyncio.IncompleteReadError, ConnectionError, TimeoutError) as errors:
            raise errors.exceptions[0]


async def main():
    server = ASRServer(Config.from_env())
    stop = asyncio.Event()
    loop = asyncio.get_running_loop()
    for sig in (signal.SIGINT, signal.SIGTERM):
        loop.add_signal_handler(sig, stop.set)
    address = await server.start()
    logging.info("Listening on %s", address)
    try:
        await stop.wait()
    finally:
        await server.close()


if __name__ == "__main__":
    logging.basicConfig(level=logging.INFO)
    asyncio.run(main())
