import assert from "node:assert/strict"
import test from "node:test"
import { resolveObjectURL } from "node:buffer"
import { runInNewContext } from "node:vm"
import { act, createElement, useState } from "react"
import { mounted } from "./mounted.mjs"

const click = { type: "hud", kind: "click", x: 625, y: 201, box: [500, 100, 730, 280], label: "点击：导出" }
const controls = { echoCancellation: true, noiseSuppression: true, autoGainControl: true, channelCount: 1 }

test("Live Voice in Desktop Theater", async t => {
  const { window, server, createRoot, find, byName, press, key } = await mounted(t)
  const { DesktopTheater } = await server.ssrLoadModule("/src/components/sandbox/DesktopTheater.tsx")
  const { pcmCapture } = await server.ssrLoadModule("/src/lib/liveAudio.ts")
  const slot = name => find(`[data-slot="${name}"]`)
  const bar = () => slot("live-bar")
  const hud = () => slot("desktop-hud")
  const toggle = () => press(byName("Live Voice"))
  const escape = () => key(document.activeElement, "Escape")
  const space = node => key(node, " ", { code: "Space" })
  const release = () => act(async () => {
    window.dispatchEvent(new KeyboardEvent("keyup", { key: " ", code: "Space", bubbles: true }))
  })

  await t.test("44.1 kHz PCM keeps fractional frames, clamps samples and commits after 750 ms", () => {
    const chunks = [], events = []
    const pcm = pcmCapture(44100, {
      onSpeechStart: () => events.push("start"), onSpeechEnd: () => events.push("end"),
      onAudio: data => chunks.push(new Int16Array(data)), onLevel() {},
    })
    pcm.push(new Float32Array(4410))
    assert.deepEqual(events, [])
    for (let i = 0; i < 120; i++) pcm.push(new Float32Array(441).fill(i % 2 ? -1 : 1))
    assert.equal(chunks.length, 10)
    assert.ok(chunks.every(chunk => chunk.length === 1920))
    assert.equal(chunks[0][0], 32767)
    assert.equal(chunks[0][160], -32768)
    pcm.push(new Float32Array(33074))
    assert.deepEqual(events, ["start"])
    pcm.push(new Float32Array(1))
    assert.deepEqual(events, ["start", "end"])
    assert.equal(chunks.reduce((total, chunk) => total + chunk.length, 0), 31200)
  })

  async function mount(t) {
    const sockets = [], spoken = [], contexts = [], tracks = [], requests = [], recognizers = []
    const canvas = document.createElement("canvas")
    let rect = { left: 10, top: 50, width: 900, height: 600 }
    canvas.getBoundingClientRect = () => rect
    const resize = new Set()
    globalThis.ResizeObserver = class {
      constructor(callback) { this.callback = callback }
      observe(element) { if (element === canvas) resize.add(this.callback) }
      disconnect() { resize.delete(this.callback) }
      unobserve() {}
    }
    globalThis.WebSocket = class {
      readyState = 0
      sent = []
      constructor(url) { this.url = url; sockets.push(this) }
      open() { this.readyState = 1; this.onopen() }
      send(data) { this.sent.push(typeof data === "string" ? JSON.parse(data) : data) }
      receive(event) { return act(async () => this.onmessage({ data: JSON.stringify(event) })) }
      close() { this.readyState = 3 }
    }
    const media = window.navigator.mediaDevices = {
      async getUserMedia(request) {
        requests.push(request)
        const track = { enabled: true, stop: t.mock.fn() }
        tracks.push(track)
        return { getTracks: () => [track] }
      },
    }
    delete window.AudioWorkletNode
    window.AudioContext = class {
      sampleRate = 48000
      close = t.mock.fn()
      constructor() { contexts.push(this) }
      createMediaStreamSource() { return { connect() {}, disconnect() {} } }
      createScriptProcessor() { return this.node = { connect() {}, disconnect() {} } }
    }
    const feed = (length, value) => act(async () => {
      contexts.at(-1).node.onaudioprocess({ inputBuffer: { getChannelData: () => new Float32Array(length).fill(value) } })
    })
    window.SpeechSynthesisUtterance = class { constructor(text) { this.text = text } }
    const synth = window.speechSynthesis = {
      speaking: false, getVoices: () => [{ lang: "en-GB" }, { lang: "zh-CN" }],
      speak(utterance) { this.speaking = true; spoken.push(utterance) },
      cancel: t.mock.fn(() => { synth.speaking = false }),
    }
    window.webkitSpeechRecognition = class {
      start() { recognizers.push(this) }
      abort = t.mock.fn()
      stop = t.mock.fn()
      result(transcript, isFinal) {
        return act(async () => this.onresult({ resultIndex: 0, results: [{ 0: { transcript }, isFinal }] }))
      }
    }
    const exit = t.mock.fn()
    const app = createRoot(find("#root"))
    const setCopilotHost = () => {}
    function Harness() {
      const [interactive, control] = useState(false)
      const [snipping, setSnipping] = useState(false)
      const vnc = { interactive, control, connection: "connected", getCanvas: () => canvas }
      return createElement(DesktopTheater, {
        stage: { running: true, vnc }, state: "running", setCopilotHost, snipping, setSnipping, exit,
      })
    }
    await act(async () => app.render(createElement(Harness)))
    let mounted = true
    async function unmount() {
      if (mounted) await act(async () => app.unmount())
      mounted = false
    }
    t.after(unmount)
    assert.equal(sockets.length + requests.length, 0)
    assert.equal(bar(), null)
    async function start(asr = true) {
      await toggle()
      const socket = sockets.at(-1)
      assert.equal(socket.url, "wss://example.org/api/sandbox/live")
      socket.open()
      await socket.receive({ type: "state", state: "listening", asr_available: asr, vision_engine: "vision" })
      return socket
    }
    return {
      sockets, synth, spoken, tracks, contexts, requests, media, feed, exit, recognizers, start, unmount,
      resize(width) { rect = { ...rect, width }; resize.forEach(callback => callback()) },
    }
  }

  await t.test("starts on demand, streams captions, speaks in the right language and stops synchronously", async t => {
    const { start, requests, contexts, tracks, synth, spoken } = await mount(t)
    const socket = await start()
    assert.deepEqual(requests, [{ audio: controls }])
    assert.deepEqual(socket.sent, [{ type: "set_mode", hands_free: true, voice_out: true }])
    assert.ok(byName("Mute microphone"))
    await socket.receive({ type: "transcript", text: "打" })
    assert.match(bar().textContent, /打/)
    await socket.receive({ type: "transcript", text: "打开文件", final: true })
    assert.match(bar().textContent, /打开文件/)
    await socket.receive({ type: "say", text: "收到" })
    assert.equal(spoken[0].voice.lang, "zh-CN")
    assert.match(bar().textContent, /收到/)
    await press(byName("Disable voice output"))
    assert.equal(synth.speaking, false)
    assert.equal(socket.sent.at(-1).voice_out, false)
    await socket.receive({ type: "say", text: "silent" })
    assert.equal(spoken.length, 1)
    await press(byName("Enable voice output"))
    await socket.receive({ type: "say", text: "Ready" })
    assert.equal(spoken[1].voice.lang, "en-GB")
    await press(byName("Stop Live"))
    assert.deepEqual(socket.sent.at(-1), { type: "interrupt", reason: "stop" })
    assert.equal(synth.speaking, false)
    assert.equal(bar(), null)
    assert.equal(socket.readyState, 3)
    assert.equal(socket.onmessage, null)
    assert.equal(contexts[0].close.mock.callCount(), 1)
    assert.equal(tracks[0].stop.mock.callCount(), 1)
  })

  await t.test("HUD follows letterboxing and resizes, preserves cursor, hides on Snip and clears", async t => {
    const { start, resize } = await mount(t)
    const socket = await start()
    await socket.receive(click)
    assert.ok(hud().classList.contains("pointer-events-none"))
    assert.equal(hud().getAttribute("aria-hidden"), "true")
    assert.equal(hud().style.top, "50px")
    assert.equal(hud().style.width, "900px")
    resize(800)
    assert.equal(hud().style.width, "800px")
    const cursor = slot("hud-cursor")
    assert.equal(cursor.textContent, click.label)
    for (const node of [cursor, slot("hud-ripple")]) {
      assert.equal(node.style.left, "62.5%")
      assert.equal(node.style.top, "20.1%")
    }
    const box = slot("hud-box").style
    assert.deepEqual([box.left, box.top, box.width, box.height], ["50%", "10%", "23%", "18%"])
    await socket.receive({ type: "hud", kind: "cursor", y: 500 })
    assert.equal(slot("hud-cursor"), cursor)
    assert.equal(cursor.style.left, "0%")
    assert.equal(slot("hud-ripple"), null)
    await press(byName("Snip"))
    assert.equal(hud(), null)
    await escape()
    assert.ok(hud())
    await socket.receive({ type: "hud", kind: "clear" })
    assert.equal(hud(), null)
  })

  await t.test("Take Control and first Escape yield immediately, idle Escape exits", async t => {
    const { start, synth, exit } = await mount(t)
    const socket = await start()
    for (const reason of ["take_control", "esc"]) {
      await socket.receive({ type: "state", state: reason === "esc" ? "thinking" : "acting" })
      assert.equal(slot("iridescent-viewport").dataset.phase, "working")
      await socket.receive(click)
      await socket.receive({ type: "say", text: "Working" })
      if (reason === "esc") await escape()
      else await press(byName("Take Control"))
      assert.equal(hud(), null)
      assert.equal(synth.speaking, false)
      assert.deepEqual(socket.sent.at(-1), { type: "interrupt", reason })
      assert.equal(slot("iridescent-viewport").dataset.phase, "ready")
      assert.equal(exit.mock.callCount(), 0)
    }
    await escape()
    assert.equal(exit.mock.callCount(), 1)
  })

  await t.test("RMS barge-in precedes PCM, silence commits once, mute gates Space and releases on blur", async t => {
    const { start, feed, tracks, synth } = await mount(t)
    const socket = await start()
    await socket.receive({ type: "say", text: "Speaking" })
    await feed(512, 0.5)
    assert.equal(synth.speaking, false)
    assert.deepEqual(socket.sent.slice(-2), [{ type: "interrupt", reason: "barge_in" }, { type: "audio_start", sample_rate: 16000 }])
    await feed(5248, 0.5)
    const pcm = socket.sent.at(-1)
    assert.ok(pcm instanceof ArrayBuffer)
    assert.equal(pcm.byteLength, 3840)
    assert.equal(new Int16Array(pcm)[0], 16384)
    await feed(36000, 0)
    await feed(36000, 0)
    assert.deepEqual(socket.sent.at(-1), { type: "audio_commit" })
    assert.equal(socket.sent.filter(e => e.type === "audio_commit").length, 1)
    await act(async () => {
      byName("Mute microphone").focus()
      byName("Mute microphone").dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 1 }))
    })
    assert.equal(document.activeElement, bar())
    const count = socket.sent.length
    await space(byName("Unmute microphone"))
    const text = document.createElement("textarea")
    slot("copilot-host").append(text)
    await space(text)
    await feed(5760, 0.5)
    assert.equal(tracks[0].enabled, false)
    assert.equal(socket.sent.length, count)
    await socket.receive({ type: "state", state: "acting" })
    await space(document.activeElement)
    assert.equal(tracks[0].enabled, true)
    await feed(512, 0.5)
    assert.equal(socket.sent.at(-2).reason, "barge_in")
    await release()
    assert.equal(tracks[0].enabled, false)
    assert.equal(socket.sent.at(-1).type, "audio_commit")
    await space(document)
    await act(async () => window.dispatchEvent(new Event("blur")))
    assert.equal(tracks[0].enabled, false)
  })

  await t.test("offline ASR uses browser interim and final results, never sends PCM, cleans up on unmount", async t => {
    const { start, feed, recognizers, unmount, tracks, synth } = await mount(t)
    const socket = await start(false)
    const [recognition] = recognizers
    assert.equal(recognition.lang, "zh-CN")
    assert.ok(recognition.continuous && recognition.interimResults)
    await feed(5760, 0.5)
    await recognition.result("列", false)
    assert.match(bar().textContent, /列/)
    assert.equal(socket.sent.length, 1)
    await recognition.result("列出文件", true)
    assert.deepEqual(socket.sent.at(-1), { type: "utterance", text: "列出文件" })
    await socket.receive({ type: "say", text: "OK" })
    await unmount()
    assert.equal(socket.readyState, 3)
    assert.equal(synth.speaking, false)
    assert.equal(recognition.abort.mock.callCount(), 1)
    assert.equal(tracks[0].stop.mock.callCount(), 1)
    await recognition.result("stale", true)
    assert.equal(socket.sent.at(-1).reason, "stop")
  })

  await t.test("the inline AudioWorklet streams mono frames and releases its module and port", async t => {
    const { start, contexts } = await mount(t)
    let url, Processor
    window.AudioContext.prototype.audioWorklet = {
      async addModule(module) {
        url = module
        runInNewContext(await resolveObjectURL(url).text(), {
          AudioWorkletProcessor: class {},
          registerProcessor(name, constructor) {
            assert.equal(name, "microphone")
            Processor = constructor
          },
        })
      },
    }
    window.AudioWorkletNode = class {
      port = { close: t.mock.fn() }
      constructor(context) { context.node = this }
      connect() {}
      disconnect() {}
    }
    const socket = await start()
    assert.ok(Processor)
    assert.equal(resolveObjectURL(url), undefined)
    const { port } = contexts[0].node
    const worklet = new Processor()
    worklet.port = { postMessage: data => port.onmessage({ data }) }
    await act(async () => {
      for (let i = 0; i < 48; i++) worklet.process([[new Float32Array(128).fill(0.25)]])
    })
    assert.equal(socket.sent.at(-1).byteLength, 3840)
    assert.equal(new Int16Array(socket.sent.at(-1))[0], 8192)
    await toggle()
    assert.equal(port.close.mock.callCount(), 1)
  })

  await t.test("an ASR outage switches to browser push-to-talk and keeps its final result on release", async t => {
    const { start, recognizers, feed } = await mount(t)
    const socket = await start()
    await feed(512, 0.75)
    await socket.receive({ type: "state", state: "listening", asr_available: false })
    await press(byName("Mute microphone"))
    assert.equal(recognizers[0].abort.mock.callCount(), 1)
    await space(document)
    const recognition = recognizers[1]
    await recognition.result("打开", false)
    await release()
    assert.equal(recognition.stop.mock.callCount(), 1)
    await recognition.result("打开文件", true)
    assert.deepEqual(socket.sent.at(-1), { type: "utterance", text: "打开文件" })
    await socket.receive({ type: "state", asr_available: true })
    await recognition.result("stale", true)
    assert.equal(socket.sent.at(-1).text, "打开文件")
  })

  await t.test("expired and interrupted HUD events cannot obscure a newer command", async t => {
    const { start, spoken } = await mount(t)
    const socket = await start()
    const timers = new Map()
    const schedule = window.setTimeout.bind(window)
    t.mock.method(window, "setTimeout", (callback, delay, ...args) => {
      if (delay !== 1550 && delay !== 1800) return schedule(callback, delay, ...args)
      timers.set(delay, callback)
      return delay
    })
    await socket.receive({ ...click, control_epoch: 7 })
    await act(async () => timers.get(1550)())
    assert.equal(hud().style.opacity, "0")
    await act(async () => timers.get(1800)())
    assert.equal(hud(), null)
    await press(byName("Take Control"))
    await socket.receive({ ...click, control_epoch: 7 })
    await socket.receive({ type: "say", text: "old", control_epoch: 7 })
    assert.equal(hud(), null)
    assert.deepEqual(spoken, [])
    await socket.receive({ ...click, control_epoch: 8 })
    assert.ok(hud())
  })

  await t.test("denied permission and missing browser recognition show recoverable errors", async t => {
    const { start, media } = await mount(t)
    media.getUserMedia = async () => { throw new DOMException("Denied", "NotAllowedError") }
    const socket = await start()
    assert.match(bar().textContent, /Microphone access denied/)
    await act(async () => socket.onclose())
    assert.match(bar().textContent, /disconnected/)
    delete window.webkitSpeechRecognition
    await start(false)
    assert.match(bar().textContent, /Speech recognition unavailable/)
    await toggle()
    assert.equal(bar(), null)
  })

  await t.test("late permission after Stop releases the track and cannot affect the next session", async t => {
    const { start, media, sockets } = await mount(t)
    const delayed = Promise.withResolvers()
    const stop = t.mock.fn()
    const original = media.getUserMedia
    media.getUserMedia = () => delayed.promise
    await toggle()
    await toggle()
    assert.equal(sockets[0].readyState, 3)
    media.getUserMedia = original
    const socket = await start()
    await act(async () => delayed.resolve({ getTracks: () => [{ stop }] }))
    assert.equal(stop.mock.callCount(), 1)
    assert.equal(socket.readyState, 1)
    assert.ok(byName("Mute microphone"))
  })
})
