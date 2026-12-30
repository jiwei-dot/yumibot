"""Exercise the actual HTTP/WebSocket listener with a deterministic recognizer."""

import asyncio
import io
import json
import os
import struct
import tempfile
import threading
import unittest
import wave
import weakref
from contextlib import redirect_stdout
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import Mock, patch

import numpy as np

import server


UPGRADE = (
    b"GET /ws/asr HTTP/1.1\r\nHost: localhost\r\n"
    b"Connection: keep-alive, Upgrade\r\nUpgrade: websocket\r\n"
    b"X-ASR-Capabilities: 1\r\n"
    b"Sec-WebSocket-Version: 13\r\n"
    b"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n"
)


def frame(opcode, data=b"", fin=True):
    mask = os.urandom(4)
    size = len(data)
    if size < 126:
        length = bytes([128 | size])
    elif size < 65536:
        length = b"\xfe" + struct.pack("!H", size)
    else:
        length = b"\xff" + struct.pack("!Q", size)
    masked = bytes(x ^ mask[i % 4] for i, x in enumerate(data))
    return bytes([opcode | (128 if fin else 0)]) + length + mask + masked


def command(kind, **params):
    return frame(1, json.dumps({"type": kind, **params}).encode())


async def receive(reader):
    async with asyncio.timeout(10):
        first, length = await reader.readexactly(2)
        if not first & 128 or length & 128:
            raise AssertionError("expected a complete unmasked server frame")
        if length in (126, 127):
            width = 2 if length == 126 else 8
            length = int.from_bytes(await reader.readexactly(width), "big")
        return first & 15, await reader.readexactly(length)


class FakeStream:
    def __init__(self):
        self.text = ""
        self.finished = False
        self.endpoint = False
        self.pending = []

    def accept_waveform(self, rate, samples):
        if self.finished:
            raise AssertionError("tried to reuse a finished stream")
        self.pending.append((rate, samples))

    def input_finished(self):
        self.finished = True


class FakeRecognizer:
    def __init__(self):
        self.streams = weakref.WeakSet()
        self.decoded = []

    def create_stream(self):
        stream = FakeStream()
        self.streams.add(stream)
        return stream

    def is_ready(self, stream):
        return bool(stream.pending)

    def decode_stream(self, stream):
        rate, samples = stream.pending.pop(0)
        self.decoded.append((rate, samples))
        if stream.finished and stream.text:
            stream.text += "!"
        elif samples.size and samples[0] == -1:
            stream.text = "你好"
        elif samples.size and samples[0] == 0.5:
            stream.text = "hello"
        elif samples.size and samples[0] > 0.9:
            stream.endpoint = True

    def get_result(self, stream):
        return stream.text

    def is_endpoint(self, stream):
        return stream.endpoint


class ConfigTests(unittest.TestCase):
    def test_speaker_discovery_and_threshold(self):
        with tempfile.TemporaryDirectory() as tmp, patch.dict(os.environ, {}, clear=True):
            root = Path(tmp)
            os.environ["ASR_MODEL_DIR"] = str(root / "model")
            self.assertIsNone(server.load_speaker(server.Config.from_env()))
            model = root / "speaker" / server.SPEAKER_MODEL
            model.parent.mkdir()
            model.touch()
            config = server.Config.from_env()
            self.assertEqual((config.speaker_model, config.speaker_threshold), (model, 0.26))
            fake = Mock()
            with patch.dict("sys.modules", sherpa_onnx=fake):
                server.load_speaker(config)
                fake.SpeakerEmbeddingExtractorConfig.assert_called_once_with(
                    model=str(model), num_threads=2, provider="cpu")
            os.environ.update(ASR_SPEAKER_MODEL="off", ASR_SPEAKER_THRESHOLD="0.4")
            config = server.Config.from_env()
            self.assertIsNone(server.load_speaker(config))
            self.assertEqual(config.speaker_threshold, 0.4)
            for value in ("nan", "-1", "1.1"):
                os.environ["ASR_SPEAKER_THRESHOLD"] = value
                with self.assertRaises(ValueError):
                    server.Config.from_env()

    def test_sense_voice_discovery_threads_and_opt_out(self):
        with tempfile.TemporaryDirectory() as directory, patch.dict(os.environ, {}, clear=True):
            root = Path(directory)
            os.environ.update(ASR_MODEL_DIR=str(root / "model"), ASR_NUM_THREADS="3",
                              ASR_SILENCE_ENDPOINT_SECONDS="0.38", ASR_VAD_MIN_SILENCE_DURATION="1")
            sibling = root / "sense-voice"
            sibling.mkdir()
            (sibling / "model.onnx").touch()
            self.assertIsNone(server.load_sense_voice(server.Config.from_env()))
            (sibling / "tokens.txt").touch()
            config = server.Config.from_env()
            self.assertEqual(config.sense_voice_dir, sibling)
            self.assertEqual(config.final_num_threads, 3)
            self.assertEqual(config.min_silence_duration, 0.38)
            fake = Mock()
            with patch.dict("sys.modules", sherpa_onnx=fake):
                server.load_sense_voice(config)
                factory = fake.OfflineRecognizer.from_sense_voice
                self.assertEqual(factory.call_args.kwargs["model"], str(sibling / "model.onnx"))
                os.environ["ASR_SENSE_VOICE_DIR"] = "off"
                self.assertIsNone(server.load_sense_voice(server.Config.from_env()))
                override = sibling.rename(root / "override")
                (override / "model.int8.onnx").touch()
                os.environ.update(ASR_SENSE_VOICE_DIR=str(override), ASR_FINAL_NUM_THREADS="4")
                server.load_sense_voice(server.Config.from_env())
                factory.assert_called_with(model=str(override / "model.int8.onnx"),
                                           tokens=str(override / "tokens.txt"), language="auto",
                                           use_itn=True, num_threads=4, provider="cpu")

    def test_vad_discovery_override_and_disable(self):
        with tempfile.TemporaryDirectory() as directory, patch.dict(
                os.environ, {"ASR_MODEL_DIR": directory}, clear=True):
            root = Path(directory)
            self.assertIsNone(server.Config.from_env().vad_model)
            default = root / "silero_vad.onnx"
            default.touch()
            self.assertEqual(server.Config(root).vad_model, default)
            self.assertEqual(server.Config.from_env().vad_threshold, 0.45)
            override = root / "other.onnx"
            override.touch()
            os.environ.update(ASR_VAD_MODEL=str(override), ASR_VAD_THRESHOLD="0.7")
            config = server.Config.from_env()
            self.assertEqual((config.vad_model, config.vad_threshold), (override, 0.7))
            override.unlink()
            self.assertIsNone(server.Config.from_env().vad_model)
            os.environ["ASR_VAD_MODEL"] = "off"
            self.assertIsNone(server.Config.from_env().vad_model)
            for value in ("nan", "-1", "1.1"):
                os.environ["ASR_VAD_THRESHOLD"] = value
                with self.assertRaises(ValueError):
                    server.Config.from_env()

    def test_loopback_and_settings(self):
        with patch.dict(os.environ, {}, clear=True):
            config = server.Config.from_env()
            self.assertEqual((config.host, config.port), ("127.0.0.1", 8095))
            self.assertEqual((config.num_threads, config.max_sessions), (2, 8))
            self.assertEqual((config.rule1, config.rule2, config.rule3), (2.4, 0.7, 12.0))
            os.environ.update(ASR_LISTEN_HOST="::1", ASR_LISTEN_PORT="9000",
                              ASR_MODEL_DIR="/model", ASR_NUM_THREADS="3",
                              ASR_MAX_CONCURRENT="4", ASR_RULE2_MIN_TRAILING_SILENCE="1.1")
            self.assertEqual(server.Config.from_env(),
                             server.Config(Path("/model"), "::1", 9000, 3, 4, rule2=1.1))
            for host in ("0.0.0.0", "::", "192.168.0.1", "example.com"):
                os.environ["ASR_LISTEN_HOST"] = host
                with self.assertRaises(ValueError):
                    server.Config.from_env()

    def test_segment_durations(self):
        with patch.dict(os.environ, {}, clear=True):
            config = server.Config.from_env()
            self.assertEqual((config.min_speech_duration, config.min_silence_duration,
                              config.max_speech_seconds), (0.096, 0.60, 12.0))
            os.environ.update(ASR_VAD_MIN_SPEECH_DURATION="0.13",
                              ASR_VAD_MIN_SILENCE_DURATION="0.42",
                              ASR_MAX_SPEECH_SECONDS="8")
            config = server.Config.from_env()
            self.assertEqual((config.min_speech_duration, config.min_silence_duration,
                              config.max_speech_seconds), (0.13, 0.42, 8.0))
            for name in ("ASR_VAD_MIN_SPEECH_DURATION", "ASR_VAD_MIN_SILENCE_DURATION",
                         "ASR_MAX_SPEECH_SECONDS"):
                with patch.dict(os.environ, {name: "0"}), self.assertRaises(ValueError):
                    server.Config.from_env()

    def test_final_gate_and_streaming_settings(self):
        with patch.dict(os.environ, {}, clear=True):
            config = server.Config.from_env()
            self.assertEqual((config.min_rms_dbfs, config.min_peak), (-55.0, 0.002))
            self.assertTrue(config.streaming_partials)
            os.environ.update(ASR_MIN_RMS_DBFS="-45", ASR_MIN_PEAK="0.01",
                              ASR_STREAMING_PARTIALS="False")
            config = server.Config.from_env()
            self.assertEqual((config.min_rms_dbfs, config.min_peak), (-45.0, 0.01))
            self.assertFalse(config.streaming_partials)
            for name, values in (("ASR_MIN_RMS_DBFS", ("nan", "-inf", "1")),
                                 ("ASR_MIN_PEAK", ("nan", "-1", "1.1")),
                                 ("ASR_STREAMING_PARTIALS", ("maybe",))):
                for value in values:
                    with patch.dict(os.environ, {name: value}), self.assertRaises(ValueError):
                        server.Config.from_env()

    def test_model_discovery_per_component(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for name in ("tokens.txt", "encoder-a.onnx", "encoder-z.int8.onnx",
                         "decoder.onnx", "joiner.int8.onnx"):
                (root / name).touch()
            files = server.model_files(root)
            self.assertEqual(files["encoder"], str(root / "encoder-z.int8.onnx"))
            self.assertEqual(files["decoder"], str(root / "decoder.onnx"))
            self.assertEqual(files["joiner"], str(root / "joiner.int8.onnx"))
            (root / "tokens.txt").unlink()
            with self.assertRaisesRegex(FileNotFoundError, "tokens.txt"):
                server.model_files(root)


class ListenerTests(unittest.IsolatedAsyncioTestCase):
    async def launch(self, service):
        self.service = service
        self.address = await service.start()
        self.addAsyncCleanup(service.close)

    async def connect(self, request=UPGRADE, status=101):
        reader, writer = await asyncio.open_connection(*self.address)
        self.addAsyncCleanup(writer.wait_closed)
        self.addCleanup(writer.close)
        writer.write(request)
        async with asyncio.timeout(5):
            headers = await reader.readuntil(b"\r\n\r\n")
        self.assertEqual(headers.split()[1], str(status).encode(), headers)
        if status == 101:
            self.assertIn(b"Upgrade: websocket\r\n", headers)
            self.assertIn(b"Connection: Upgrade\r\n", headers)
            self.assertIn(b"Sec-WebSocket-Accept: s3pPLMBiTxaQ9kYGzzhZRbK+xOo=\r\n", headers)
            opcode, payload = await receive(reader)
            self.assertEqual(opcode, 1)
            self.assertEqual(json.loads(payload), {"type": "capabilities", "gate_v1": True,
                                                   "speaker_available": self.service.speaker is not None})
        return reader, writer

    async def health(self):
        reader, _ = await self.connect(b"GET /health HTTP/1.1\r\nHost: localhost\r\n\r\n", 200)
        async with asyncio.timeout(3):
            return json.loads(await reader.read())

    async def transcript(self, reader, text, final, **fields):
        opcode, payload = await receive(reader)
        self.assertEqual(opcode, 1)
        self.assertEqual(json.loads(payload), {
            "type": "transcript", "text": text, "final": final, **fields,
        })

    async def speech_onset(self, reader, uid):
        opcode, data = await receive(reader)
        self.assertEqual(opcode, 1)
        self.assertEqual(json.loads(data), {"type": "vad", "speech": True, "utterance_id": uid})


class ServerTests(ListenerTests):
    async def asyncSetUp(self):
        self.rec = FakeRecognizer()
        config = server.Config(Path("/mock"), port=0)
        await self.launch(server.ASRServer(config, lambda _: self.rec))

    async def test_health_and_invalid_handshakes(self):
        self.assertEqual(await self.health(), {
            "status": "ok", "model_dir": "/mock", "active_sessions": 0, "max_sessions": 8,
            "sense_voice_enabled": False, "speaker_enabled": False, "streaming_partials": True, "min_rms_dbfs": -55.0,
        })
        await self.connect(UPGRADE.replace(b"/ws/asr", b"/unknown"), 404)
        await self.connect(UPGRADE.replace(b"13\r\n", b"12\r\n"), 426)
        await self.connect(UPGRADE.replace(b"dGhl", b"!!!!"), 400)
        await self.connect(UPGRADE.replace(b"keep-alive, Upgrade", b"close"), 400)
        self.assertEqual(self.service.active, 0)

    async def test_pcm_partial_dedup_commit_and_next_utterance(self):
        reader, writer = await self.connect()
        audio = frame(2, struct.pack("<hhhh", -32768, 0, 16384, 32767))
        writer.write(audio + audio + frame(2, b"\x00\x40") + command("commit"))
        await self.transcript(reader, "你好", False)
        await self.transcript(reader, "hello", False)
        await self.transcript(reader, "hello!", True)
        rate, samples = self.rec.decoded[0]
        self.assertEqual(rate, 16000)
        self.assertEqual(samples.dtype, np.float32)
        np.testing.assert_array_equal(samples, [-1, 0, 0.5, 32767 / 32768])
        np.testing.assert_array_equal(self.rec.decoded[-1][1], np.zeros(6400))
        writer.write(command("commit") + audio)
        await self.transcript(reader, "", True, empty=True)
        await self.transcript(reader, "你好", False)

    async def test_start_reset_discard_buffer_and_preserve_rate(self):
        reader, writer = await self.connect()
        audio = frame(2, b"\x00\x80")
        writer.write(audio + command("start", sample_rate=8000) + command("commit")
                     + audio + command("reset") + command("commit") + frame(9, b"done"))
        await self.transcript(reader, "你好", False)
        await self.transcript(reader, "", True, empty=True)
        await self.transcript(reader, "你好", False)
        await self.transcript(reader, "", True, empty=True)
        self.assertEqual(await receive(reader), (10, b"done"))
        self.assertEqual([rate for rate, _ in self.rec.decoded], [16000, 8000, 8000, 8000])
        self.assertEqual(len(self.rec.decoded[-1][1]), 3200)
        writer.write(command("start") + audio)
        await self.transcript(reader, "你好", False)
        self.assertEqual(self.rec.decoded[-1][0], 16000)

    async def test_audio_aliases_round_trip_id_and_empty_commit(self):
        reader, writer = await self.connect()
        uid = "句" * 128
        writer.write(command("audio_start", utterance_id=uid, sample_rate=8000)
                     + frame(2, b"\x00\x80") + command("audio_commit", utterance_id=uid)
                     + command("commit", utterance_id=uid)
                     + command("start", utterance_id="silent") + frame(2, bytes(320))
                     + command("audio_commit") + frame(9))
        await self.transcript(reader, "你好", False, utterance_id=uid)
        await self.transcript(reader, "你好!", True, utterance_id=uid)
        await self.transcript(reader, "", True, utterance_id="silent", empty=True)
        self.assertEqual(await receive(reader), (10, b""))
        self.assertEqual([rate for rate, _ in self.rec.decoded], [8000, 8000, 16000, 16000])

    async def test_reset_and_stale_commands_cannot_finish_a_new_utterance(self):
        reader, writer = await self.connect()
        writer.write(command("start", utterance_id="old") + frame(2, b"\x00\x80")
                     + command("reset", utterance_id="old") + command("commit", utterance_id="old")
                     + command("audio_start", utterance_id="new") + frame(2, b"\x00\x40")
                     + command("audio_commit", utterance_id="old") + command("reset", utterance_id="old")
                     + command("commit", utterance_id="new") + frame(9))
        await self.transcript(reader, "你好", False, utterance_id="old")
        await self.transcript(reader, "hello", False, utterance_id="new")
        await self.transcript(reader, "hello!", True, utterance_id="new")
        self.assertEqual(await receive(reader), (10, b""))

    async def test_named_endpoint_retires_id_and_ignores_trailing_audio_and_commit(self):
        reader, writer = await self.connect()
        audio = frame(2, b"\x00\x40")
        endpoint = frame(2, b"\xff\x7f")
        late = command("audio_commit", utterance_id="first")
        writer.write(command("start", utterance_id="first") + audio + endpoint
                     + command("reset", utterance_id="first") + audio + late
                     + command("start", utterance_id="second") + audio + late + command("commit")
                     + command("start", utterance_id="silent") + endpoint
                     + command("commit", utterance_id="silent") + frame(9))
        await self.transcript(reader, "hello", False, utterance_id="first")
        await self.transcript(reader, "hello", True, utterance_id="first")
        await self.transcript(reader, "hello", False, utterance_id="second")
        await self.transcript(reader, "hello!", True, utterance_id="second")
        await self.transcript(reader, "", True, utterance_id="silent", empty=True)
        self.assertEqual(await receive(reader), (10, b""))

    async def test_endpoint_resets_and_allows_same_partial_again(self):
        reader, writer = await self.connect()
        audio = frame(2, b"\x00\x40")
        writer.write(audio + frame(2, b"\xff\x7f") + audio)
        await self.transcript(reader, "hello", False)
        await self.transcript(reader, "hello", True)
        await self.transcript(reader, "hello", False)
        self.assertEqual(len(self.rec.streams), 1)

    async def test_fragmentation_control_frames_extended_lengths_and_close(self):
        reader, writer = await self.connect()
        start = frame(1, b'{"ty', fin=False) + frame(0, b'pe":"start"}')
        writer.write(start + frame(2, b"\x00", fin=False) + frame(9, b"check"))
        self.assertEqual(await receive(reader), (10, b"check"))
        rest = frame(10) + frame(0, b"\x80" + bytes(256))
        writer.write(rest[:10])
        await writer.drain()
        await asyncio.sleep(0)
        writer.write(rest[10:] + frame(2, b"\x00\x40" + bytes(65536)))
        await self.transcript(reader, "你好", False)
        await self.transcript(reader, "hello", False)
        close = struct.pack("!H", 1000) + b"bye"
        writer.write(frame(8, close))
        self.assertEqual(await receive(reader), (8, close))
        self.assertEqual(await asyncio.wait_for(reader.read(), 2), b"")
        self.assertEqual((await self.health())["active_sessions"], 0)
        self.assertFalse(self.rec.streams)

    async def test_default_limit_accepts_eight_sessions(self):
        for _ in range(8):
            await self.connect()
        await self.connect(status=503)
        self.assertEqual((await self.health())["active_sessions"], 8)

    async def test_two_isolated_sessions_and_abrupt_disconnect(self):
        first, a = await self.connect()
        second, b = await self.connect()
        self.assertEqual((await self.health())["active_sessions"], 2)
        a.write(frame(2, b"\x00\x80"))
        b.write(frame(2, b"\x00\x40"))
        await self.transcript(first, "你好", False)
        await self.transcript(second, "hello", False)
        a.write(command("reset") + frame(9))
        self.assertEqual(await receive(first), (10, b""))
        b.write(command("commit"))
        await self.transcript(second, "hello!", True)
        a.write(b"\x82\x82\x01")
        a.close()
        await a.wait_closed()
        async with asyncio.timeout(2):
            while (await self.health())["active_sessions"] != 1:
                await asyncio.sleep(0.01)
        self.assertFalse(self.rec.streams)  # The other connection is idle after commit.
        b.write(frame(2, b"\x00\x40"))
        await self.transcript(second, "hello", False)
        self.assertEqual(len(self.rec.streams), 1)
        await self.connect()

    async def test_protocol_errors_close_and_release_slot(self):
        for bad, code in [
            (b"\x82\x00", 1002), (frame(0), 1002), (frame(9, fin=False), 1002),
            (frame(1, fin=False) + frame(2), 1002), (frame(8, b"\x01"), 1002),
            (frame(1, b"\xff"), 1007), (frame(2, b"\x01"), 1007),
            (command("start", mode="unknown"), 1008),
            (command("start", sample_rate=-1), 1008), (frame(1, b"{"), 1008),
            (command("start", utterance_id=123), 1008),
            (command("audio_start", utterance_id="x" * 129), 1008),
            (command("commit", utterance_id=None), 1008),
            (command("audio_commit", utterance_id=[]), 1008),
            (command("reset", utterance_id=False), 1008),
            (command("start", utterance_id="\ud800"), 1008),
            (b"\x82\xff" + struct.pack("!Q", server.MAX_MESSAGE + 1), 1009),
        ]:
            with self.subTest(code=code, frame=bad):
                reader, writer = await self.connect()
                writer.write(bad)
                self.assertEqual(await receive(reader), (8, struct.pack("!H", code)))
                self.assertEqual(self.service.active, 0)

    async def test_shutdown_closes_idle_clients(self):
        reader, writer = await self.connect()
        writer.write(frame(9))
        self.assertEqual(await receive(reader), (10, b""))
        await asyncio.wait_for(self.service.close(), 2)
        self.assertEqual(await receive(reader), (8, struct.pack("!H", 1001)))
        self.assertEqual(self.service.active, 0)
        self.assertFalse(self.service.clients)
        self.assertFalse(self.rec.streams)


class FakeVad:
    """A marker opens the gate until a stop marker or an explicit reset."""

    def reset(self):
        self.detected = False

    def accept_waveform(self, samples):
        if samples[0] == 0.25:
            self.detected = True
        elif samples[0] == -0.25:
            self.detected = False

    def is_speech_detected(self):
        return self.detected

    def empty(self):
        return True


class VadTests(ListenerTests):
    speech = struct.pack("<h", 8192) * server.VAD_WINDOW
    noise = struct.pack("<h", 16384) * server.VAD_WINDOW

    async def asyncSetUp(self):
        self.rec = FakeRecognizer()
        config = server.Config(Path("/mock"), port=0)
        await self.launch(server.ASRServer(config, lambda _: self.rec, lambda _: FakeVad()))

    async def test_noise_never_creates_recognizer_stream_and_commits_once(self):
        reader, writer = await self.connect()
        commit = command("commit", utterance_id="noise")
        with patch.object(self.rec, "create_stream", side_effect=AssertionError) as create:
            writer.write(command("start", utterance_id="noise") + frame(2, self.noise * 50)
                         + commit + frame(2, self.speech) + commit + frame(9))
            await self.transcript(reader, "", True, utterance_id="noise", empty=True)
            self.assertEqual(await receive(reader), (10, b""))
            create.assert_not_called()

    async def test_fragmented_preroll_and_silence_after_speech(self):
        reader, writer = await self.connect()
        audio = bytes(4096) + self.noise * 12 + self.speech
        stop = struct.pack("<h", -8192) * server.VAD_WINDOW
        writer.write(frame(2, audio[:330]) + frame(2, audio[330:])
                     + frame(2, stop + self.noise * 12) + command("commit"))
        await self.transcript(reader, "hello", False)
        await self.transcript(reader, "hello!", True)
        decoded = np.concatenate([samples for _, samples in self.rec.decoded])
        expected = self.noise * 12 + self.speech + stop + bytes(2 * 6400)
        np.testing.assert_array_equal(decoded, np.frombuffer(expected, "<i2") / 32768.0)

    async def test_isolation_start_reset_and_commit_clear_state(self):
        first, a = await self.connect()
        second, b = await self.connect()
        a.write(frame(2, self.speech) + frame(9))
        self.assertEqual(await receive(first), (10, b""))
        b.write(frame(2, self.noise) + command("commit"))
        await self.transcript(second, "", True, empty=True)
        for kind in ("reset", "start", "commit"):
            a.write(frame(2, self.speech) + command(kind)
                    + frame(2, self.noise) + command("commit"))
            if kind == "commit":
                await self.transcript(first, "", True, empty=True)
            await self.transcript(first, "", True, empty=True)
        # Pending samples and pre-roll from an interrupted utterance must also go.
        self.rec.decoded.clear()
        a.write(frame(2, self.noise + self.noise[:32]) + command("start")
                + frame(2, self.speech[:400]) + command("commit"))
        await self.transcript(first, "", True, empty=True)
        self.assertEqual(len(self.rec.decoded), 2)
        np.testing.assert_array_equal(self.rec.decoded[0][1][:200], np.full(200, 0.25))

    async def test_endpoint_while_padding_last_window_emits_one_final(self):
        reader, writer = await self.connect()
        for uid in ("", "named"):
            writer.write(command("start", utterance_id=uid)
                         + frame(2, self.speech + b"\xff\x7f") + command("commit") + frame(9))
            fields = {"utterance_id": uid} if uid else {}
            await self.transcript(reader, "", True, empty=True, **fields)
            self.assertEqual(await receive(reader), (10, b""))

    async def test_non_16khz_passes_through(self):
        reader, writer = await self.connect()
        writer.write(command("start", sample_rate=8000) + frame(2, self.noise) + command("commit"))
        await self.transcript(reader, "hello", False)
        await self.transcript(reader, "hello!", True)
        self.assertEqual([rate for rate, _ in self.rec.decoded], [8000, 8000])

    async def test_continuous_noise_then_two_endpoints_in_one_stream(self):
        reader, writer = await self.connect()
        uid = "secret-id"
        with self.assertLogs(level="INFO") as logs:
            writer.write(command("start", utterance_id=uid, mode="continuous")
                         + frame(2, self.noise * 938) + frame(9, b"idle"))
            self.assertEqual(await receive(reader), (10, b"idle"))
            self.assertFalse(self.rec.decoded)
            endpoint = struct.pack("<h", 32767) * server.VAD_WINDOW
            phrase = self.noise * 12 + self.speech + endpoint
            audio = phrase + self.noise * 300 + phrase
            writer.write(frame(2, audio[:len(phrase)+10]) + frame(2, audio[len(phrase)+10:])
                         + command("commit", utterance_id=uid) + frame(9))
            for _ in range(2):
                await self.transcript(reader, "hello", False, utterance_id=uid)
                await self.transcript(reader, "hello", True, utterance_id=uid)
            await self.transcript(reader, "", True, empty=True, utterance_id=uid)
            self.assertEqual(await receive(reader), (10, b""))
        data = " ".join(logs.output)
        self.assertNotIn(uid, data)
        self.assertNotIn("hello", data)
        self.assertGreaterEqual(data.count("reason=vad_rejected"), 14)
        self.assertEqual(data.count("reason=endpoint"), 2)
        for field in ("session_id", "mode", "audio_ms", "speech_ms", "vad_windows",
                      "chars", "empty", "reason", "decode_ms"):
            self.assertIn(field + "=", data)

    async def test_max_length_caps_preroll_and_preserves_next_tail(self):
        session = server.Session(self.rec, FakeVad(), capture=True)
        phrase = self.noise * 12 + self.speech * 375
        events = session.process(2, phrase + self.noise[:24])
        self.assertEqual(session.received, len(phrase) // 2 + 12)
        self.assertEqual(session.pending.size, 12)
        final, = [e for e in events if isinstance(e, server.Final)]
        self.assertEqual(final.reason, "max_len")
        self.assertEqual(final.audio.size, 12 * server.SAMPLE_RATE)
        self.assertEqual(final.resolve()["text"], "hello!")
        events = session.process(2, self.noise[24:] + self.speech * 375)
        final, = [e for e in events if isinstance(e, server.Final)]
        self.assertEqual(final.speech_ms, 12000)
        self.assertEqual(final.resolve()["text"], "hello!")

    async def test_short_fillers_punctuation_and_real_commands(self):
        reader, writer = await self.connect()
        for text, windows, expected in [
            ("？！…", 30, ""), ("嗯。", 1, ""), ("呃", 1, ""), ("啊", 1, ""),
            ("哦", 1, ""), ("唉", 1, ""), ("UM!", 1, ""), ("uh", 1, ""),
            ("停", 1, "停"), ("嗯，停", 1, "嗯，停"), ("啊", 30, "啊"),
        ]:
            with self.subTest(text=text, windows=windows), patch.object(
                    self.rec, "get_result", lambda stream: text if stream.finished else ""):
                writer.write(frame(2, self.speech * windows) + command("commit"))
                await self.transcript(reader, expected, True, **({} if expected else {"empty": True}))


class FakeSenseVoice:
    def __init__(self, *texts):
        self.texts = iter(texts)
        self.inputs = []

    def create_stream(self):
        return FakeStream()

    def decode_stream(self, stream):
        self.inputs.append(stream.pending.pop())
        result = next(self.texts)
        stream.result = SimpleNamespace(text=result) if isinstance(result, str) else result


class TwoPassTests(ListenerTests):
    speech = VadTests.speech
    noise = VadTests.noise
    stop = struct.pack("<h", -8192) * server.VAD_WINDOW

    async def start_two_pass(self, *texts, **env):
        self.online = FakeRecognizer()
        self.offline = FakeSenseVoice(*texts)
        with patch.dict(os.environ, dict(ASR_MODEL_DIR="/mock", ASR_LISTEN_PORT="0", **env), clear=True):
            config = server.Config.from_env()
        await self.launch(server.ASRServer(config, lambda _: self.online, lambda _: FakeVad(),
                                           lambda _: self.offline))
        self.assertTrue((await self.health())["sense_voice_enabled"])
        return await self.connect()

    async def test_near_silence_skips_sense_voice_even_when_vad_opens(self):
        with tempfile.TemporaryDirectory() as tmp:
            reader, writer = await self.start_two_pass("Okay.", ASR_DEBUG_DIR=tmp)
            # One 3-LSB sample per 192 samples gives -103.6 dBFS RMS.
            tiny = np.zeros(16000, dtype="<i2")
            tiny[::192] = 3
            faint = np.zeros_like(tiny)
            faint[::440] = 1  # -116.7 dBFS RMS.
            click = np.zeros_like(tiny)
            click[0] = 327  # Peak passes, RMS fails.
            low_peak = np.full_like(tiny, 60)  # RMS passes, peak fails.
            cases = (tiny, faint, click, low_peak, np.zeros_like(tiny))
            with (patch.object(FakeVad, "is_speech_detected", return_value=True),
                  patch.object(self.online, "get_result", lambda stream: "hello" if stream.finished else ""),
                  patch.object(self.offline, "create_stream") as create,
                  self.assertLogs(level="INFO") as logs):
                for pcm in cases:
                    writer.write(frame(2, pcm.tobytes()) + command("commit"))
                    await self.transcript(reader, "", True, empty=True)
                create.assert_not_called()
            self.assertFalse(self.offline.inputs)
            data = " ".join(logs.output)
            self.assertEqual(data.count("reason=silence_rejected"), len(cases))
            self.assertEqual(data.count("final_ms=0 "), len(cases))
            self.assertNotIn("Okay.", data)
            self.assertNotIn("hello", data)
            files = list(Path(tmp).glob("*.json"))
            self.assertEqual(len(files), len(cases))
            for path in files:
                metadata = json.loads(path.read_text())
                self.assertEqual(metadata["reason"], "silence_rejected")
                self.assertEqual(metadata["final_ms"], 0)
                self.assertTrue(metadata["empty"])

    async def test_quiet_speech_preserves_okay(self):
        reader, writer = await self.start_two_pass("<|en|><|Speech|>Okay.")
        # A deterministic -30 dBFS RMS waveform, independent of VAD and ASR models.
        samples = np.sin(2 * np.pi * 200 * np.arange(16000) / 16000)
        pcm = (samples * np.sqrt(2) * 10 ** (-30 / 20) * 32768).astype("<i2")
        with patch.object(FakeVad, "is_speech_detected", return_value=True):
            writer.write(frame(2, pcm.tobytes()) + command("commit"))
            await self.transcript(reader, "Okay.", True)
        self.assertEqual(len(self.offline.inputs), 1)

    async def test_nonspeech_tags_and_native_metadata_override_zipformer(self):
        rejected = ["<|BGM|>Okay.", "<|NOSPEECH|>にもほ。", "<|Noise|>noise",
                    "<|Applause|>yes", "<|Laughter|>ha",
                    SimpleNamespace(text="Okay.", event="<|BGM|>", lang="<|en|>"),
                    SimpleNamespace(text="Okay.", lang="<|nospeech|>")]
        reader, writer = await self.start_two_pass(
            *rejected, SimpleNamespace(text="<|BGM|>Okay.", event="<|Speech|>"))
        with self.assertLogs(level="INFO") as logs:
            for _ in rejected:
                writer.write(frame(2, self.noise + self.speech + self.stop))
                await self.transcript(reader, "hello", False)
                await self.transcript(reader, "", True, empty=True)
            writer.write(frame(2, self.speech + self.stop))
            await self.transcript(reader, "Okay.", True)
        self.assertEqual(" ".join(logs.output).count("reason=nonspeech_event"), len(rejected))
        self.assertNotIn("Okay.", " ".join(logs.output))

    async def test_sense_voice_only_continuous_silence_limit_and_commit(self):
        reader, writer = await self.start_two_pass(
            "第一句", "第二句", "第三句", ASR_STREAMING_PARTIALS="false", ASR_MAX_SPEECH_SECONDS="0.128")
        self.assertFalse((await self.health())["streaming_partials"])
        self.assertIsNone(self.service.recognizer)
        phrases = [self.noise + self.speech + self.stop, self.speech * 4, self.speech[:400]]
        with patch.object(self.online, "create_stream") as create, self.assertLogs(level="INFO") as logs:
            writer.write(command("start", mode="continuous", utterance_id="mic")
                         + frame(2, b"".join(phrases)) + command("commit") + frame(9))
            for text in ("第一句", "第二句", "第三句"):
                await self.speech_onset(reader, "mic")
                await self.transcript(reader, text, True, utterance_id="mic")
            self.assertEqual(await receive(reader), (10, b""))
            create.assert_not_called()
        self.assertFalse(self.online.decoded)
        for phrase, (_, samples) in zip(phrases, self.offline.inputs, strict=True):
            np.testing.assert_array_equal(samples, np.frombuffer(phrase, "<i2") / 32768)
        data = " ".join(logs.output)
        for reason in ("silence", "max_len", "commit"):
            self.assertIn("reason=" + reason, data)
        self.assertEqual(data.count("decode_ms=0"), 3)

    async def test_no_vad_uses_configured_energy_thresholds(self):
        reader, writer = await self.start_two_pass(
            "Okay.", ASR_STREAMING_PARTIALS="false", ASR_MIN_RMS_DBFS="-20", ASR_MIN_PEAK="0.2")
        self.assertEqual((await self.health())["min_rms_dbfs"], -20)
        writer.write(command("start", sample_rate=8000))
        for pcm in (np.full(8000, 4096, dtype="<i2"), np.array([8192] + [0] * 7999, dtype="<i2")):
            writer.write(frame(2, pcm.tobytes()) + command("commit"))
            await self.transcript(reader, "", True, empty=True)
        writer.write(frame(2, self.speech) + command("commit"))
        await self.transcript(reader, "Okay.", True)
        self.assertEqual(len(self.offline.inputs), 1)

    async def test_partials_remain_available_without_sense_voice(self):
        config = server.Config(Path("/mock"), port=0, streaming_partials=False, sense_voice_dir=Path("off"))
        await self.launch(server.ASRServer(config, lambda _: FakeRecognizer()))
        self.assertTrue((await self.health())["streaming_partials"])
        reader, writer = await self.connect()
        writer.write(frame(2, self.noise) + command("commit"))
        await self.transcript(reader, "hello", False)
        await self.transcript(reader, "hello!", True)

    async def test_fast_silence_final_replaces_partial_and_preserves_raw_preroll(self):
        reader, writer = await self.start_two_pass(
            "<|zh|><|NEUTRAL|><|Speech|><|withitn|> 打开git hub、chrome、EXCEL、p d f和b 站。 ")
        writer.write(command("start", utterance_id="voice") + frame(2, self.noise * 16 + self.speech))
        await self.transcript(reader, "hello", False, utterance_id="voice")
        # No Zipformer endpoint, commit, timer, or extra PCM after the falling VAD edge.
        writer.write(frame(2, self.stop))
        await self.transcript(reader, "打开GitHub、Chrome、Excel、PDF和B站。", True, utterance_id="voice")
        rate, samples = self.offline.inputs[0]
        self.assertEqual((rate, samples.dtype), (16000, np.float32))
        expected = self.noise * 12 + self.speech + self.stop
        np.testing.assert_array_equal(samples, np.frombuffer(expected, "<i2") / 32768)
        writer.write(command("commit", utterance_id="voice") + frame(9))
        self.assertEqual(await receive(reader), (10, b""))

    async def test_slow_final_allows_live_ingestion_and_orders_continuous_results(self):
        reader, writer = await self.start_two_pass("第一句", "第二句")
        entered, release, second = threading.Event(), threading.Event(), threading.Event()
        offline_decode = self.offline.decode_stream
        online_decode = self.online.decode_stream

        def blocked(stream):
            entered.set()
            release.wait(5)
            offline_decode(stream)

        def observe(stream):
            online_decode(stream)
            if entered.is_set():
                second.set()

        self.offline.decode_stream = blocked
        self.online.decode_stream = observe
        uid = "mic"
        try:
            writer.write(command("start", mode="continuous", utterance_id=uid)
                         + frame(2, self.noise * 63 + self.speech + self.stop))
            await self.transcript(reader, "hello", False, utterance_id=uid)
            self.assertTrue(await asyncio.to_thread(entered.wait, 2))
            writer.write(frame(9, b"ping") + frame(2, self.noise * 20 + self.speech * 2 + self.stop))
            self.assertTrue(await asyncio.to_thread(second.wait, 2))
        finally:
            release.set()
        await self.transcript(reader, "第一句", True, utterance_id=uid)
        self.assertEqual(await receive(reader), (10, b"ping"))
        await self.transcript(reader, "hello", False, utterance_id=uid)
        await self.transcript(reader, "第二句", True, utterance_id=uid)
        self.assertEqual([len(samples) for _, samples in self.offline.inputs],
                         [14 * server.VAD_WINDOW, 15 * server.VAD_WINDOW])

    async def test_commit_short_commands_filters_and_zipformer_endpoint(self):
        reader, writer = await self.start_two_pass("停", "好", "确认", "取消", "嗯。", "…", "excellent")
        writer.write(frame(2, self.noise) + command("commit"))
        await self.transcript(reader, "", True, empty=True)
        self.assertFalse(self.offline.inputs)
        for text in ("停", "好", "确认", "取消", "", ""):
            writer.write(frame(2, self.speech[:400]) + command("commit"))
            await self.transcript(reader, text, True, **({} if text else {"empty": True}))
            self.assertEqual(len(self.offline.inputs[-1][1]), 200)
        writer.write(frame(2, self.speech + b"\xff\x7f" * server.VAD_WINDOW))
        await self.transcript(reader, "excellent", True)

    async def test_debug_disabled_and_decode_failure_is_private(self):
        reader, writer = await self.start_two_pass("好")
        self.assertIsNone(self.service.debug)
        with patch.object(server.DebugRing, "save") as save, self.assertLogs(level="INFO") as logs:
            writer.write(frame(2, self.speech + self.stop))
            await self.transcript(reader, "好", True)
            with patch.object(self.offline, "decode_stream", side_effect=RuntimeError("sensitive")):
                writer.write(frame(2, self.noise + self.speech + self.stop))
                await self.transcript(reader, "hello", False)
                await self.transcript(reader, "hello!", True)
            save.assert_not_called()
        data = " ".join(logs.output)
        self.assertIn("engine=zipformer", data)
        self.assertNotIn("sensitive", data)
        self.assertNotIn("hello", data)

    def test_debug_long_recordings_stay_under_byte_budget(self):
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            other = directory / "unrelated.wav"
            other.touch()
            ring = server.DebugRing(directory, 30)
            audio = np.zeros(12 * server.SAMPLE_RATE, dtype=np.float32)
            for _ in range(30):
                ring.save(audio, server.SAMPLE_RATE, {})
            self.assertTrue(other.exists())
            self.assertLess(sum(p.stat().st_size for p in directory.iterdir()), 10_000_000)
            self.assertEqual(len(list(directory.glob("*.json"))), 26)

    async def test_debug_rotation_pcm_metadata_privacy_and_write_error(self):
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp) / "private"
            texts = [f"私密内容{i}" for i in range(5)]
            reader, writer = await self.start_two_pass(
                *texts, ASR_DEBUG_DIR=str(directory), ASR_DEBUG_MAX_FILES="3")
            audio = self.noise + self.speech + self.stop
            with self.assertLogs(level="INFO") as logs, redirect_stdout(io.StringIO()) as output:
                for text in texts[:4]:
                    writer.write(frame(2, audio))
                    await self.transcript(reader, "hello", False)
                    await self.transcript(reader, text, True)
                with patch.object(Path, "open", side_effect=OSError("disk full")):
                    writer.write(frame(2, audio))
                    await self.transcript(reader, "hello", False)
                    await self.transcript(reader, texts[-1], True)
            data = " ".join(logs.output) + output.getvalue()
            for private in ("私密内容", "hello"):
                self.assertNotIn(private, data)
            for field in ("engine=sense_voice", "final_ms=", "decode_ms=", "reason=silence"):
                self.assertIn(field, data)
            self.assertEqual(directory.stat().st_mode & 0o777, 0o700)
            self.assertEqual(len(list(directory.iterdir())), 6)
            for path, text in zip(sorted(directory.glob("*.json")), texts[1:4], strict=True):
                metadata = json.loads(path.read_text())
                self.assertEqual(set(metadata), {"timestamp", "mode", "reason", "audio_ms", "speech_ms",
                                                 "decode_ms", "final_ms", "zipformer_text", "final_text", "empty"})
                self.assertEqual(metadata["final_text"], text)
                self.assertEqual(metadata["zipformer_text"], "hello!")
                self.assertEqual(metadata["audio_ms"], 96)
                self.assertEqual(metadata["speech_ms"], 32)
                self.assertFalse(metadata["empty"])
                with wave.open(str(path.with_suffix(".wav"))) as wav:
                    self.assertEqual(wav.getparams()[:3], (1, 2, 16000))
                    self.assertEqual(wav.readframes(wav.getnframes()), audio)


class FakeSpeaker:
    dim = 2

    def __init__(self, *scores):
        self.scores = iter(scores)
        self.calls = 0

    def create_stream(self):
        return FakeStream()

    def is_ready(self, stream):
        return stream.finished and bool(stream.pending)

    def compute(self, stream):
        self.calls += 1
        score = next(self.scores)
        return [score * 3, np.sqrt(1 - score ** 2) * 3]


class SpeechGateTests(ListenerTests):
    speech = VadTests.speech
    noise = VadTests.noise
    stop = TwoPassTests.stop
    start = command("start", gate=True, mode="continuous", utterance_id="mic", sample_rate=16000)
    lock = command("set_speaker", enabled=True, embedding=[1, 0], threshold=0.4)

    async def open_gate(self, *scores, speaker=True, vad=True):
        self.speaker = FakeSpeaker(*scores) if speaker else None
        self.online = FakeRecognizer()
        self.offline = FakeSenseVoice()
        config = server.Config(Path("/mock"), port=0)
        await self.launch(server.ASRServer(config, lambda _: self.online,
                                           lambda _: FakeVad() if vad else None,
                                           lambda _: self.offline, lambda _: self.speaker))
        self.service.debug = Mock()
        self.reader, self.writer = await self.connect()

    async def events(self, data):
        self.writer.write(data + frame(9, b"done"))
        result = []
        while True:
            opcode, raw = await receive(self.reader)
            if opcode == 10:
                self.assertEqual(raw, b"done")
                break
            self.assertEqual(opcode, 1)
            event = json.loads(raw)
            if event["type"] == "speech_gate":
                self.assertEqual(event.pop("utterance_id"), "mic")
                self.assertEqual(event.pop("type"), "speech_gate")
            result.append(event)
        self.assertFalse(self.online.decoded)
        self.assertFalse(self.offline.inputs)
        self.service.debug.save.assert_not_called()
        return result

    async def test_silence_noise_fragmented_preroll_and_unpadded_commit(self):
        await self.open_gate()
        silence = frame(2, bytes(16000 * 2))
        self.assertEqual(await self.events(self.start + silence * 60 + frame(2, self.noise * 10)), [])
        onset = 60 * 16000 + 10 * 512
        audio = self.speech * 4 + self.stop
        self.assertEqual(await self.events(frame(2, audio[:174]) + frame(2, audio[174:])), [
            dict(state="candidate", segment_id=1, start_sample=onset - 3200),
            dict(state="open", segment_id=1, start_sample=onset - 3200, through_sample=onset + 512),
            dict(state="advance", segment_id=1, through_sample=onset + 2048),
            dict(state="closed", segment_id=1, end_sample=onset + 2560)])
        # The previous segment cannot be replayed as the next one's pre-roll.
        tail = await self.events(frame(2, self.speech[:114]) + command("commit"))
        self.assertEqual(tail[0], dict(state="candidate", segment_id=2, start_sample=onset + 2560))
        self.assertEqual(tail[-1], dict(state="closed", segment_id=2, end_sample=onset + 2617))
        restart = await self.events(self.start + frame(2, self.speech))
        self.assertEqual(restart[0], dict(state="candidate", segment_id=1, start_sample=0))
        self.assertEqual(self.speaker.calls, 0)

    async def test_verify_voiced_time_exact_threshold_and_rolling_rejection(self):
        await self.open_gate(0.4, 0.399)
        # The detector stays active in trailing silence. Only voiced samples count.
        self.assertEqual(await self.events(self.lock + self.start + frame(2, self.speech * 24 + bytes(4096))),
                         [dict(state="candidate", segment_id=1, start_sample=0)])
        self.assertEqual(self.speaker.calls, 0)
        self.assertEqual(await self.events(frame(2, self.speech)), [
            dict(state="open", segment_id=1, start_sample=0, through_sample=29 * 512)])
        progress = await self.events(frame(2, self.speech * 60 + self.stop))
        self.assertEqual([e["state"] for e in progress], ["advance"] * 8 + ["rejected"])
        self.assertEqual(self.speaker.calls, 2)

    async def test_stranger_short_utterance_and_extraction_error(self):
        await self.open_gate(0.399, 0.4)
        rejected = await self.events(self.start + self.lock + frame(2, self.speech * 80 + self.stop))
        self.assertEqual(rejected, [dict(state="candidate", segment_id=1, start_sample=0),
                                    dict(state="rejected", segment_id=1)])
        self.assertEqual(self.speaker.calls, 1)
        short = await self.events(frame(2, self.speech * 5) + command("commit"))
        self.assertEqual(short, [dict(state="candidate", segment_id=2, start_sample=81 * 512),
                                 dict(state="open", segment_id=2, start_sample=81 * 512,
                                      through_sample=86 * 512),
                                 dict(state="closed", segment_id=2, end_sample=86 * 512)])
        failed = await self.events(frame(2, self.speech * 10 + self.stop))
        self.assertEqual([e["state"] for e in failed], ["candidate", "rejected"])
        unlocked = await self.events(command("speaker_clear") + frame(2, self.speech))
        self.assertEqual([e["state"] for e in unlocked], ["candidate", "open"])

    async def test_missing_speaker_and_invalid_rate(self):
        await self.open_gate(speaker=False)
        events = await self.events(self.lock + self.start + frame(2, self.speech * 30 + self.stop))
        self.assertEqual([e["state"] for e in events], ["candidate", "rejected"])
        events = await self.events(command("speaker_clear") + command("enroll_start")
                                   + frame(2, self.speech * 30 + self.stop))
        self.assertEqual(events[0]["reason"], "unavailable")
        self.assertEqual([e["state"] for e in events[1:]], ["candidate", "rejected"])
        events = await self.events(command("enroll_cancel") + frame(2, self.speech))
        self.assertEqual([e["state"] for e in events], ["candidate", "open"])
        self.writer.write(command("start", gate=True, sample_rate=8000, utterance_id="mic"))
        self.assertEqual(await receive(self.reader), (8, struct.pack("!H", 1008)))

    async def test_missing_vad_cannot_fall_back_to_transcription(self):
        await self.open_gate(vad=False)
        self.writer.write(self.start + frame(2, self.speech))
        self.assertEqual(await receive(self.reader), (8, struct.pack("!H", 1008)))
        self.assertFalse(self.online.decoded)

    async def test_enrollment_rejects_and_keeps_inflight_sample_offsets(self):
        await self.open_gate(1, 1)
        audio = self.speech * 50 + self.stop + self.speech * 20
        events = await self.events(self.start + command("enroll_speaker", enrollment_id=3) + frame(2, audio))
        self.assertEqual(events[:2], [dict(state="candidate", segment_id=1, start_sample=0),
                                      dict(state="rejected", segment_id=1)])
        self.assertEqual(events[2], dict(type="speaker_enrolled", ok=True, embedding=[1.0, 0.0],
                                         enrollment_id=3, speech_ms=1600))
        self.assertEqual(len(events), 3)
        following = await self.events(self.lock + frame(2, self.speech * 25))
        self.assertEqual(following[0], dict(state="candidate", segment_id=2, start_sample=len(audio)//2))
        self.assertEqual(following[1]["through_sample"], len(audio)//2 + 12800)


class SpeakerTests(ListenerTests):
    async def start_speaker(self, scores, *texts, vad=False):
        self.speaker = FakeSpeaker(*scores)
        self.offline = FakeSenseVoice(*texts)
        config = server.Config(Path("/mock"), port=0)
        await self.launch(server.ASRServer(config, lambda _: FakeRecognizer(),
                                           lambda _: FakeVad() if vad else None,
                                           lambda _: self.offline, lambda _: self.speaker))
        self.assertTrue((await self.health())["speaker_enabled"])
        return await self.connect()

    async def test_enroll_only_voiced_frames_silero_and_continuous_gate(self):
        reader, writer = await self.start_speaker([1, 0.219, 0.405], "verified", vad=True)
        self.service.debug = Mock()
        audio = TwoPassTests.noise + TwoPassTests.speech * 50 + TwoPassTests.stop
        with self.assertLogs(level="INFO") as logs:
            writer.write(command("start", mode="continuous", utterance_id="mic")
                         + command("enroll_speaker") + frame(2, bytes(65536) + audio + audio) + frame(9))
            enrolled = json.loads((await receive(reader))[1])
            self.assertEqual(enrolled, {"type": "speaker_enrolled", "ok": True,
                                        "embedding": [1.0, 0.0], "speech_ms": 1600})
            self.assertEqual(await receive(reader), (10, b""))  # In-flight PCM was discarded.
            self.assertFalse(self.offline.inputs)
            writer.write(command("set_speaker", embedding=[2, 0], enabled=True)
                         + frame(2, audio + audio))
            await self.transcript(reader, "", True, empty=True, utterance_id="mic")
            await self.transcript(reader, "verified", True, utterance_id="mic")
        self.assertEqual(len(self.offline.inputs), 1)
        self.service.debug.save.assert_not_called()
        data = " ".join(logs.output)
        self.assertIn("reason=speaker_rejected speaker_cos=0.219 engine=none final_ms=0", data)
        for private in ("hello", "verified", "embedding", "[1.0"):
            self.assertNotIn(private, data)

    async def test_enrollment_pause_uses_longer_silero_endpoint_and_bypasses_zipformer(self):
        class TimedVad(FakeVad):
            def __init__(self, config):
                self.limit = config.min_silence_duration * server.SAMPLE_RATE

            def reset(self):
                super().reset()
                self.quiet = 0

            def accept_waveform(self, samples):
                if samples.any():
                    self.detected, self.quiet = True, 0
                else:
                    self.quiet += len(samples)
                    if self.quiet >= self.limit:
                        self.detected = False

        config = server.Config(Path("/mock"), port=0)
        rec = FakeRecognizer()
        await self.launch(server.ASRServer(config, lambda _: rec, TimedVad,
                                           lambda _: FakeSenseVoice("normal"), lambda _: FakeSpeaker(1)))
        reader, writer = await self.connect()
        # A Zipformer endpoint marker and 704 ms of silence must not end the first half.
        half = b"\xff\x7f" * server.VAD_WINDOW * 22
        silence = bytes(2 * server.VAD_WINDOW)
        writer.write(command("enroll_speaker") + frame(2, half + silence * 22)
                     + frame(2, half + silence * 31) + frame(9))
        self.assertEqual(await receive(reader), (10, b""))  # Still listening at 992 ms.
        self.assertFalse(rec.decoded)
        writer.write(frame(2, silence))
        result = json.loads((await receive(reader))[1])
        self.assertEqual((result["type"], result["ok"]), ("speaker_enrolled", True))
        writer.write(command("set_speaker", enabled=False)
                     + frame(2, TwoPassTests.speech * 22 + silence * 22))
        await self.transcript(reader, "normal", True)  # Restore the normal 600 ms endpoint.

    async def test_enrollment_retry_ignores_inflight_pcm_and_never_transcribes(self):
        reader, writer = await self.start_speaker([None, 1])
        speech = b"\x00\x40" * 11200
        pause = bytes(22400)  # 700 ms, no Silero installed.
        end = bytes(32000)
        phrase = speech + pause + speech + end
        for attempt, audio, reason in [(1, speech + end, "too_short"), (2, phrase, "extraction_failed")]:
            writer.write(command("enroll_speaker", enrollment_id=attempt)
                         + frame(2, audio) + frame(2, phrase) + command("commit") + frame(9))
            result = json.loads((await receive(reader))[1])
            self.assertEqual(result, {"type": "speaker_enrolled", "ok": False,
                                      "enrollment_id": attempt, "reason": reason})
            self.assertEqual(await receive(reader), (10, b""))
        writer.write(command("enroll_speaker", enrollment_id=3) + frame(2, phrase))
        result = json.loads((await receive(reader))[1])
        self.assertEqual((result["type"], result["ok"], result["speech_ms"], result["enrollment_id"]),
                         ("speaker_enrolled", True, 1400, 3))
        self.assertFalse(self.offline.inputs)

    async def test_cancel_enroll_discards_partial_audio_and_resumes_same_stream(self):
        reader, writer = await self.start_speaker([], "normal")
        speech = b"\x00\x40" * 8000
        writer.write(command("start", mode="continuous", utterance_id="mic")
                     + command("enroll_speaker") + frame(2, speech) + command("cancel_enroll") + frame(9))
        self.assertEqual(await receive(reader), (10, b""))
        writer.write(frame(2, speech) + command("commit"))
        await self.transcript(reader, "hello", False, utterance_id="mic")
        await self.transcript(reader, "normal", True, utterance_id="mic")
        self.assertEqual(len(self.offline.inputs[0][1]), 8000)
        self.assertEqual(self.speaker.calls, 0)

    async def test_enrollment_short_silent_and_exact_minimum(self):
        reader, writer = await self.start_speaker([1])
        speech = b"\x00\x40" * 19200
        for audio in (b"", bytes(64000), speech[:-320] + bytes(32000), b"\x01\x00" * 32000):
            writer.write(command("enroll_speaker") + frame(2, audio) + command("commit"))
            self.assertEqual(json.loads((await receive(reader))[1]),
                             {"type": "speaker_enrolled", "ok": False, "reason": "too_short"})
        self.assertEqual(self.speaker.calls, 0)
        writer.write(command("enroll_speaker") + command("start", utterance_id="single")
                     + frame(2, speech) + command("commit"))
        enrolled = json.loads((await receive(reader))[1])
        self.assertEqual(enrolled["speech_ms"], 1200)
        self.assertTrue(enrolled["ok"])
        self.assertFalse(self.offline.inputs)

    async def test_threshold_boundaries_silence_and_fail_closed(self):
        reader, writer = await self.start_speaker([0.199, 0.20, 0.259, 0.26, 0.19, 0.21],
                                                  "short", "long", "floor", "disabled", "empty")
        writer.write(command("set_speaker", enabled=True, embedding=[1, 0]))
        writer.write(frame(2, bytes(64000)) + command("commit"))
        await self.transcript(reader, "", True, empty=True)
        self.assertEqual(self.speaker.calls, 0)
        for duration, text in [(1100, ""), (1499, "short"), (1500, ""), (1500, "long")]:
            writer.write(frame(2, b"\x00\x40" * (16 * duration)) + command("commit"))
            await self.transcript(reader, text, True, **({} if text else {"empty": True}))
        writer.write(command("set_speaker", embedding=[1, 0], threshold=0.25))
        for text in ("", "floor", ""):  # Last extraction raises StopIteration.
            writer.write(frame(2, b"\x00\x40" * 16000) + command("commit"))
            await self.transcript(reader, text, True, **({} if text else {"empty": True}))
        self.assertEqual(len(self.offline.inputs), 3)
        for params, text in [({"enabled": False}, "disabled"), ({"embedding": []}, "empty")]:
            writer.write(command("set_speaker", embedding=[1, 0]) + command("set_speaker", **params)
                         + frame(2, b"\x00\x40" * 16000) + command("commit"))
            await self.transcript(reader, "hello", False)
            await self.transcript(reader, text, True)

    async def test_short_speech_reduces_custom_threshold_by_six_points(self):
        reader, writer = await self.start_speaker([0.33, 0.34], "accepted")
        writer.write(command("set_speaker", embedding=[1, 0], threshold=0.40))
        for text in ("", "accepted"):
            writer.write(frame(2, b"\x00\x40" * 16000) + command("commit"))
            await self.transcript(reader, text, True, **({} if text else {"empty": True}))

    async def test_bad_references_close_without_decoding(self):
        await self.start_speaker([])
        for values in ([0, 0], [1], [1, None], [1, float("nan")]):
            reader, writer = await self.connect()
            writer.write(command("set_speaker", enabled=True, embedding=values))
            self.assertEqual(await receive(reader), (8, struct.pack("!H", 1008)))
        self.assertFalse(self.offline.inputs)


SMOKE_DIR = os.getenv("ASR_SMOKE_MODEL_DIR") or os.getenv("ASR_MODEL_DIR")


@unittest.skipUnless(SMOKE_DIR and (Path(SMOKE_DIR) / "test_wavs/1.wav").is_file(),
                     "set ASR_MODEL_DIR with bilingual test WAVs for real Zipformer")
class ZipformerSmokeTest(ListenerTests):
    async def test_real_3dspeaker_same_and_different_speakers(self):
        root = Path(SMOKE_DIR)
        with patch.dict(os.environ, {"ASR_MODEL_DIR": str(root), "ASR_LISTEN_PORT": "0"}):
            config = server.Config.from_env()
        if config.speaker_model is None:
            self.skipTest("optional 3D-Speaker model unavailable")

        def recording(name):
            path = root / "test_wavs" / name
            if not path.is_file():
                self.skipTest("bilingual speaker fixtures unavailable")
            with wave.open(str(path)) as wav:
                return wav.readframes(wav.getnframes())

        # Two disjoint segments from the same recording, then another talker.
        same, other = recording("1.wav"), recording("0.wav")
        split = len(same) // 4 * 2
        offline = FakeSenseVoice("accepted")
        await self.launch(await asyncio.to_thread(server.ASRServer, config, lambda _: None,
                                                  lambda _: None, lambda _: offline))
        reader, writer = await self.connect()
        writer.write(command("enroll_speaker") + frame(2, same[:split]) + command("commit"))
        result = json.loads((await receive(reader))[1])
        self.assertTrue(result["ok"])
        self.assertEqual(len(result["embedding"]), 512)
        self.assertAlmostEqual(np.linalg.norm(result["embedding"]), 1, places=5)
        writer.write(command("set_speaker", enabled=True, embedding=result["embedding"])
                     + frame(2, same[split:]) + command("commit")
                     + frame(2, other) + command("commit"))
        await self.transcript(reader, "accepted", True)
        await self.transcript(reader, "", True, empty=True)
        self.assertEqual(len(offline.inputs), 1)

    async def test_real_sense_voice_only_continuous_wav(self):
        root = Path(SMOKE_DIR)
        with patch.dict(os.environ, {"ASR_MODEL_DIR": str(root), "ASR_LISTEN_PORT": "0",
                                     "ASR_STREAMING_PARTIALS": "false", "ASR_FINAL_NUM_THREADS": "4",
                                     "ASR_DEBUG_DIR": ""}):
            config = server.Config.from_env()
        if config.sense_voice_dir is None or config.vad_model is None:
            self.skipTest("optional SenseVoice or Silero model unavailable")
        online = Mock(side_effect=AssertionError("Zipformer should not load"))
        await self.launch(await asyncio.to_thread(server.ASRServer, config, online))
        online.assert_not_called()
        reader, writer = await self.connect()
        with wave.open(str(root / "test_wavs/1.wav")) as wav:
            audio = wav.readframes(wav.getnframes())
        samples = np.frombuffer(audio, "<i2").astype(np.float64)
        gain = 32768 * 10 ** (-30 / 20) / np.sqrt(np.mean(samples ** 2))
        quiet = (samples * gain).clip(-32768, 32767).astype("<i2").tobytes()
        writer.write(command("start", mode="continuous", utterance_id="mic")
                     + frame(2, audio + bytes(32000) + quiet + bytes(32000)) + frame(9))
        for _ in range(2):
            await self.speech_onset(reader, "mic")
            opcode, data = await receive(reader)
            self.assertEqual(opcode, 1)
            event = json.loads(data)
            self.assertEqual(event["utterance_id"], "mic")
            self.assertTrue(event["final"])
            self.assertIn("意思", event["text"])
        self.assertEqual(await receive(reader), (10, b""))

    async def test_real_two_pass_wav(self):
        root = Path(SMOKE_DIR)
        with patch.dict(os.environ, {"ASR_MODEL_DIR": str(root), "ASR_LISTEN_PORT": "0",
                                     "ASR_STREAMING_PARTIALS": "true", "ASR_DEBUG_DIR": ""}):
            config = server.Config.from_env()
        if config.sense_voice_dir is None:
            self.skipTest("optional SenseVoice model unavailable")
        await self.launch(await asyncio.to_thread(server.ASRServer, config))
        self.assertTrue((await self.health())["sense_voice_enabled"])
        reader, writer = await self.connect()
        with wave.open(str(root / "test_wavs/1.wav")) as wav:
            audio = wav.readframes(wav.getnframes())
        with self.assertLogs(level="INFO") as logs:
            writer.write(command("start", utterance_id="two-pass"))
            for offset in range(0, len(audio), 3200):
                writer.write(frame(2, audio[offset:offset + 3200]))
            writer.write(frame(2, bytes(32000)) if config.vad_model else command("commit"))
            partial = False
            while True:
                opcode, payload = await receive(reader)
                self.assertEqual(opcode, 1)
                event = json.loads(payload)
                self.assertEqual(event["utterance_id"], "two-pass")
                if event["final"]:
                    self.assertTrue(partial)
                    self.assertIn("意思", event["text"])
                    break
                partial = True
        self.assertIn("engine=sense_voice", " ".join(logs.output))

    async def test_real_streaming_wav(self):
        root = Path(SMOKE_DIR)
        config = server.Config(root, port=0, sense_voice_dir=Path("off"))
        await self.launch(await asyncio.to_thread(server.ASRServer, config))
        reader, writer = await self.connect()
        with wave.open(str(root / "test_wavs/1.wav")) as wav:
            self.assertEqual((wav.getframerate(), wav.getnchannels(), wav.getsampwidth()), (16000, 1, 2))
            audio = wav.readframes(wav.getnframes())
        cases = {"explicit": audio, "endpoint": audio}
        if (root / "silero_vad.onnx").is_file():
            self.assertIsNotNone(config.vad_model)
            rng = np.random.default_rng(42)
            noise = rng.normal(0, 0.04, 24000)
            writer.write(command("start", utterance_id="noise")
                         + frame(2, (noise * 32768).astype("<i2").tobytes())
                         + command("commit", utterance_id="noise") + frame(9))
            await self.transcript(reader, "", True, utterance_id="noise", empty=True)
            self.assertEqual(await receive(reader), (10, b""))
            speech = np.frombuffer(audio, "<i2")
            for path in sorted((root / "test_wavs").glob("*.wav")):
                with wave.open(str(path)) as wav:
                    if (wav.getframerate(), wav.getnchannels(), wav.getsampwidth()) != (16000, 1, 2):
                        continue
                    samples = np.frombuffer(wav.readframes(wav.getnframes()), "<i2")
                cases["quiet-" + path.stem] = (samples * 10 ** (-12 / 20)).astype("<i2").tobytes()
            mixed = speech + rng.normal(0, 0.015, speech.size) * 32768
            cases["mixed"] = mixed.clip(-32768, 32767).astype("<i2").tobytes()
        # Reuse the connection after commit, then let silence trigger the endpoint.
        for uid, audio in cases.items():
            writer.write(command("audio_start", sample_rate=16000, utterance_id=uid))
            for offset in range(0, len(audio), 3200):
                writer.write(frame(2, audio[offset:offset + 3200]))
            commit = command("audio_commit", utterance_id=uid)
            end = frame(2, bytes(2 * 16000 * 2)) if uid == "endpoint" else commit
            writer.write(end + frame(9, b"done"))
            partials, finals = [], []
            while True:
                opcode, data = await receive(reader)
                if opcode == 10:
                    break
                self.assertEqual(opcode, 1)
                event = json.loads(data)
                self.assertEqual(event["type"], "transcript")
                self.assertEqual(event["utterance_id"], uid)
                self.assertTrue(event["text"])
                (finals if event["final"] else partials).append(event["text"])
            self.assertTrue(partials)
            self.assertEqual(len(finals), 1)
            if uid in ("mixed", "quiet-1"):
                self.assertIn("ALWAYS", finals[0].upper())
                self.assertIn("意思", finals[0])
            writer.write(commit + frame(9, b"after"))
            self.assertEqual(await receive(reader), (10, b"after"))

        if config.vad_model:
            # No commit, reset, or second start between real utterances.
            writer.write(command("start", utterance_id="mic", mode="continuous"))
            for _ in range(30):
                noise = rng.normal(0, 0.04, 16000)
                writer.write(frame(2, (noise * 32768).astype("<i2").tobytes()))
                await asyncio.sleep(0)
            writer.write(frame(9, b"idle"))
            self.assertEqual(await receive(reader), (10, b"idle"))
            for uid in ("explicit", "explicit", "quiet-1"):
                writer.write(frame(2, cases[uid]))
                for _ in range(3):
                    noise = rng.normal(0, 0.04, 16000)
                    writer.write(frame(2, (noise * 32768).astype("<i2").tobytes()))
                writer.write(frame(9, b"boundary"))
                finals = []
                while True:
                    opcode, data = await receive(reader)
                    if opcode == 10:
                        break
                    event = json.loads(data)
                    self.assertEqual(event["utterance_id"], "mic")
                    if event["final"]:
                        finals.append(event["text"])
                # At -12 dB Zipformer may also endpoint at the internal pause.
                if uid == "explicit":
                    self.assertEqual(len(finals), 1)
                self.assertNotIn("", finals)
                self.assertIn("ALWAYS", " ".join(finals).upper())
                self.assertIn("意思", "".join(finals))

        writer.write(command("start", utterance_id="silent") + frame(2, bytes(3200))
                     + command("commit", utterance_id="silent"))
        await self.transcript(reader, "", True, utterance_id="silent", empty=True)


if __name__ == "__main__":
    unittest.main()
