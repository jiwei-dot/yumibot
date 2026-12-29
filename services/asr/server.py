"""Loopback-only streaming ASR for the YumiBot gateway."""

import asyncio
import base64
import hashlib
import ipaddress
import json
import logging
import math
import os
import signal
import struct
import unicodedata
from collections import deque
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass
from http import HTTPStatus
from pathlib import Path

import numpy as np


SAMPLE_RATE = 16000
VAD_WINDOW = 512  # 32 ms at 16 kHz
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
    rule2: float = 0.9
    rule3: float = 20.0
    vad_model: Path | None = None
    vad_threshold: float = 0.55

    def __post_init__(self):
        if not ipaddress.ip_address(self.host).is_loopback:
            raise ValueError("ASR_LISTEN_HOST must be a loopback IP")
        if not 0 <= self.port <= 65535:
            raise ValueError("invalid ASR_LISTEN_PORT")
        if min(self.num_threads, self.max_sessions) < 1:
            raise ValueError("ASR_NUM_THREADS and ASR_MAX_CONCURRENT must be positive")
        if not all(math.isfinite(x) and x > 0 for x in (self.rule1, self.rule2, self.rule3)):
            raise ValueError("endpoint durations must be positive and finite")
        if not 0 < self.vad_threshold < 1:
            raise ValueError("ASR_VAD_THRESHOLD must be between 0 and 1")
        model = self.vad_model or self.model_dir / "silero_vad.onnx"
        if model == Path("off") or not model.is_file():
            model = None
        object.__setattr__(self, "vad_model", model)

    @classmethod
    def from_env(cls):
        env = os.environ.get
        vad_model = env("ASR_VAD_MODEL", "").strip()
        return cls(
            model_dir=Path(env("ASR_MODEL_DIR", "~/.local/share/yumibot/asr")).expanduser(),
            host=env("ASR_LISTEN_HOST", cls.host),
            port=int(env("ASR_LISTEN_PORT", cls.port)),
            num_threads=int(env("ASR_NUM_THREADS", cls.num_threads)),
            max_sessions=int(env("ASR_MAX_CONCURRENT", cls.max_sessions)),
            rule1=float(env("ASR_RULE1_MIN_TRAILING_SILENCE", cls.rule1)),
            rule2=float(env("ASR_RULE2_MIN_TRAILING_SILENCE", cls.rule2)),
            rule3=float(env("ASR_RULE3_MIN_UTTERANCE_LENGTH", cls.rule3)),
            vad_model=Path(vad_model).expanduser() if vad_model else None,
            vad_threshold=float(env("ASR_VAD_THRESHOLD", cls.vad_threshold)),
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


def load_vad(config):
    if config.vad_model is None:
        return None
    import sherpa_onnx

    model = sherpa_onnx.VadModelConfig(
        silero_vad=sherpa_onnx.SileroVadModelConfig(
            model=str(config.vad_model), threshold=config.vad_threshold,
            min_silence_duration=0.35, min_speech_duration=0.18, window_size=VAD_WINDOW,
        ),
        sample_rate=SAMPLE_RATE, num_threads=1, provider="cpu",
    )
    return sherpa_onnx.VoiceActivityDetector(model)


class WebSocketError(Exception):
    def __init__(self, code):
        self.code = code


class Session:
    """One connection's state. All recognizer calls run on the inference worker."""

    def __init__(self, recognizer, vad=None):
        self.recognizer = recognizer
        self.vad = vad
        self.preroll = deque(maxlen=8)  # 256 ms before the first positive window
        self.rate = SAMPLE_RATE
        self.restart()

    def restart(self, utterance_id=""):
        # A finished stream cannot accept more input. A new stream also drops
        # undecoded features and resampler state on an explicit interruption.
        self.gated = self.vad is not None and self.rate == SAMPLE_RATE
        if self.vad is not None:
            self.vad.reset()
        self.preroll.clear()
        self.pending = np.empty(0, dtype=np.float32)
        self.speech_samples = 0
        # None retires a named utterance. An empty ID is an active anonymous one.
        self.utterance_id = utterance_id
        self.stream = None
        if utterance_id is not None and not self.gated:
            self.stream = self.recognizer.create_stream()
        self.partial = ""

    def process(self, opcode, data):
        if opcode == 2:
            if self.utterance_id is None:
                return []  # PCM already in flight when a named utterance ended.
            samples = np.frombuffer(data, dtype="<i2").astype(np.float32) / 32768.0
            if self.gated:
                return self.gate(samples)
            self.speech_samples += samples.size
            return self.decode(samples, final=False)

        try:
            command = json.loads(data.decode("utf-8"))
        except UnicodeDecodeError:
            raise WebSocketError(1007) from None
        except (ValueError, RecursionError):
            raise WebSocketError(1008) from None
        if not isinstance(command, dict):
            raise WebSocketError(1008)
        kind = command.get("type")
        utterance_id = command.get("utterance_id", "")
        if (not isinstance(utterance_id, str) or len(utterance_id) > 128
                or any("\ud800" <= c <= "\udfff" for c in utterance_id)):
            raise WebSocketError(1008)
        if kind in ("start", "audio_start"):
            rate = command.get("sample_rate", SAMPLE_RATE)
            if type(rate) is not int or not 8000 <= rate <= 48000:
                raise WebSocketError(1008)
            self.rate = rate
            self.restart(utterance_id)
            return []
        if kind not in ("reset", "commit", "audio_commit"):
            raise WebSocketError(1008)
        if utterance_id and utterance_id != self.utterance_id:
            return []  # A stale command must never flush or discard newer audio.
        if kind == "reset":
            self.restart()
            return []
        if self.utterance_id is None:
            return []
        return self.commit()

    def commit(self):
        events = []
        if self.gated and self.pending.size:
            # Complete the last VAD window without losing a short speech tail.
            events = self.gate(np.zeros(VAD_WINDOW - self.pending.size, dtype=np.float32))
            if events and events[-1]["final"]:
                if self.utterance_id == "":
                    self.restart()
                return events
        if self.gated and not self.speech_samples:
            events.append(self.transcript("", True))
            self.restart(None if self.utterance_id else "")
            return events
        silence = np.zeros(round(self.rate * 0.4), dtype=np.float32)
        return events + self.decode(silence, final=True)

    def gate(self, samples):
        # Inspect every window even when a single WebSocket message contains
        # both speech and silence. Keep incomplete windows across messages.
        if self.pending.size:
            samples = np.concatenate((self.pending, samples))
        end = samples.size - samples.size % VAD_WINDOW
        self.pending = samples[end:].copy()
        events = []
        for offset in range(0, end, VAD_WINDOW):
            window = samples[offset:offset + VAD_WINDOW]
            self.vad.accept_waveform(window)
            # We use the live decision, so discard queued completed segments.
            while not self.vad.empty():
                self.vad.pop()
            if self.vad.is_speech_detected():
                self.speech_samples += window.size
                if self.preroll:
                    window = np.concatenate((*self.preroll, window))
                    self.preroll.clear()
            else:
                # Advance Zipformer's endpoint clock with silence only once
                # a rejected window ages out of the pre-roll after speech.
                advance = self.speech_samples and len(self.preroll) == self.preroll.maxlen
                self.preroll.append(window)
                if not advance:
                    continue
                window = np.zeros_like(window)
            events.extend(self.decode(window, final=False))
            if self.utterance_id is None:
                break
        return events

    def transcript(self, text, final):
        if final and text:
            token = "".join(c for c in text if not unicodedata.category(c).startswith("P")).strip()
            if not token or (self.speech_samples < self.rate * 0.8 and token.casefold() in FILLERS):
                text = ""
        event = {"type": "transcript", "text": text, "final": final}
        if self.utterance_id:
            event["utterance_id"] = self.utterance_id
        if final and not text:
            event["empty"] = True
        return event

    def decode(self, samples, final):
        if self.stream is None:
            self.stream = self.recognizer.create_stream()
        rec, stream = self.recognizer, self.stream
        stream.accept_waveform(self.rate, samples)
        if final:
            stream.input_finished()
        events = []
        endpoint = False
        while rec.is_ready(stream):
            rec.decode_stream(stream)
            if final:
                continue
            text = rec.get_result(stream).strip()
            endpoint = rec.is_endpoint(stream)
            if endpoint or (text and text != self.partial):
                events.append(self.transcript(text, endpoint))
            if endpoint:
                if self.utterance_id:
                    break
                rec.reset(stream)
                self.speech_samples = 0
            self.partial = "" if endpoint else text
        if final:
            text = rec.get_result(stream).strip()
            events.append(self.transcript(text, True))
        if self.utterance_id and (final or endpoint):
            # Retire the stream until the next start so in-flight audio and
            # trailing commits cannot produce a second final for this ID.
            self.restart(None)
        elif final:
            self.restart()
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


async def messages(reader, writer):
    kind = None
    buf = bytearray()
    while True:
        fin, opcode, data = await read_frame(reader, MAX_MESSAGE - len(buf))
        if opcode == 8:
            validate_close(data)
            await send_frame(writer, 8, data)
            return
        if opcode == 9:
            await send_frame(writer, 10, data)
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
    def __init__(self, config, recognizer_factory=load_recognizer, vad_factory=load_vad):
        self.config = config
        self.recognizer = recognizer_factory(config)
        self.vad_factory = vad_factory
        # Serialize native operations across streams without blocking HTTP or
        # WebSocket I/O. ONNX itself uses config.num_threads for CPU inference.
        self.worker = ThreadPoolExecutor(max_workers=1)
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
            await self.websocket(reader, writer)
        except WebSocketError as exc:
            await send_frame(writer, 8, struct.pack("!H", exc.code))
        except asyncio.CancelledError:
            if self.listener.is_serving():
                raise
            writer.write(struct.pack("!BBH", 0x88, 2, 1001))  # Going Away
        finally:
            self.active -= 1

    def new_session(self):
        return Session(self.recognizer, self.vad_factory(self.config))

    async def websocket(self, reader, writer):
        run = asyncio.get_running_loop().run_in_executor
        session = await run(self.worker, self.new_session)
        async for opcode, data in messages(reader, writer):
            events = await run(self.worker, session.process, opcode, data)
            for payload in events:
                await send_frame(writer, 1, json.dumps(payload, ensure_ascii=False).encode())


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
