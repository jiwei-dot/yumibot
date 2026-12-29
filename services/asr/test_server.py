"""Exercise the actual HTTP/WebSocket listener with a deterministic recognizer."""

import asyncio
import json
import os
import struct
import tempfile
import unittest
import wave
import weakref
from pathlib import Path
from unittest.mock import patch

import numpy as np

import server


UPGRADE = (
    b"GET /ws/asr HTTP/1.1\r\nHost: localhost\r\n"
    b"Connection: keep-alive, Upgrade\r\nUpgrade: websocket\r\n"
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
        self.resets = 0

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

    def reset(self, stream):
        self.resets += 1
        stream.endpoint = False
        stream.text = ""


class ConfigTests(unittest.TestCase):
    def test_loopback_and_settings(self):
        with patch.dict(os.environ, {}, clear=True):
            config = server.Config.from_env()
            self.assertEqual((config.host, config.port), ("127.0.0.1", 8095))
            self.assertEqual((config.num_threads, config.max_sessions), (2, 8))
            self.assertEqual((config.rule1, config.rule2, config.rule3), (2.4, 0.9, 20.0))
            os.environ.update(ASR_LISTEN_HOST="::1", ASR_LISTEN_PORT="9000",
                              ASR_MODEL_DIR="/model", ASR_NUM_THREADS="3",
                              ASR_MAX_CONCURRENT="4", ASR_RULE2_MIN_TRAILING_SILENCE="1.1")
            self.assertEqual(server.Config.from_env(),
                             server.Config(Path("/model"), "::1", 9000, 3, 4, rule2=1.1))
            for host in ("0.0.0.0", "::", "192.168.0.1", "example.com"):
                os.environ["ASR_LISTEN_HOST"] = host
                with self.assertRaises(ValueError):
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


class ServerTests(ListenerTests):
    async def asyncSetUp(self):
        self.rec = FakeRecognizer()
        config = server.Config(Path("/mock"), port=0)
        await self.launch(server.ASRServer(config, lambda _: self.rec))

    async def test_health_and_invalid_handshakes(self):
        self.assertEqual(await self.health(), {
            "status": "ok", "model_dir": "/mock", "active_sessions": 0, "max_sessions": 8,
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
        self.assertEqual(self.rec.resets, 1)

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
        self.assertEqual(len(self.rec.streams), 1)
        await self.connect()

    async def test_protocol_errors_close_and_release_slot(self):
        for bad, code in [
            (b"\x82\x00", 1002), (frame(0), 1002), (frame(9, fin=False), 1002),
            (frame(1, fin=False) + frame(2), 1002), (frame(8, b"\x01"), 1002),
            (frame(1, b"\xff"), 1007), (frame(2, b"\x01"), 1007),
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


@unittest.skipUnless(os.getenv("ASR_SMOKE_MODEL_DIR"), "set ASR_SMOKE_MODEL_DIR for real Zipformer")
class ZipformerSmokeTest(ListenerTests):
    async def test_real_streaming_wav(self):
        root = Path(os.environ["ASR_SMOKE_MODEL_DIR"])
        config = server.Config(root, port=0)
        await self.launch(await asyncio.to_thread(server.ASRServer, config))
        reader, writer = await self.connect()
        with wave.open(str(root / "test_wavs/1.wav")) as wav:
            self.assertEqual((wav.getframerate(), wav.getnchannels(), wav.getsampwidth()), (16000, 1, 2))
            audio = wav.readframes(wav.getnframes())
        # Reuse the connection after commit, then let silence trigger the endpoint.
        for uid in ("explicit", "endpoint"):
            writer.write(command("audio_start", sample_rate=16000, utterance_id=uid))
            for offset in range(0, len(audio), 3200):
                writer.write(frame(2, audio[offset:offset + 3200]))
            commit = command("audio_commit", utterance_id=uid)
            end = commit if uid == "explicit" else frame(2, bytes(2 * 16000 * 2))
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
            writer.write(commit + frame(9, b"after"))
            self.assertEqual(await receive(reader), (10, b"after"))

        writer.write(command("start", utterance_id="silent") + frame(2, bytes(3200))
                     + command("commit", utterance_id="silent"))
        await self.transcript(reader, "", True, utterance_id="silent", empty=True)


if __name__ == "__main__":
    unittest.main()
