import assert from "node:assert/strict"
import test from "node:test"
import { resolveObjectURL } from "node:buffer"
import { runInNewContext } from "node:vm"
import { act, createElement, useState } from "react"
import { mounted } from "./mounted.mjs"

const click = { type: "hud", kind: "click", x: 625, y: 201, box: [500, 100, 730, 280], label: "点击：导出" }
const controls = { echoCancellation: true, noiseSuppression: true, autoGainControl: true, channelCount: 1 }

test("Live Voice in Desktop Theater", async t => {
  const { window, server, createRoot, find, byName, press, key, action, input } = await mounted(t)
  const { DesktopTheater } = await server.ssrLoadModule("/src/components/sandbox/DesktopTheater.tsx")
  const { createAudioPlayer, pcmCapture } = await server.ssrLoadModule("/src/lib/liveAudio.ts")
  const slot = name => find(`[data-slot="${name}"]`)
  const bar = () => slot("command-capsule")
  const hud = () => slot("desktop-hud")
  const toggle = () => press(byName("Live Voice"))
  const escape = () => key(document.activeElement, "Escape")
  const space = node => key(node, " ", { code: "Space" })
  const release = () => act(async () => {
    window.dispatchEvent(new KeyboardEvent("keyup", { key: " ", code: "Space", bubbles: true }))
  })

  function phase(expected) {
    assert.equal(slot("iridescent-frame").dataset.phase, expected)
    assert.equal(slot("iridescent-viewport").dataset.phase, expected)
  }

  const continuous = { type: "audio_start", mode: "continuous", sample_rate: 16000 }
  const preference = "yumibot.live.handsFree"
  function recording(rate) {
    const events = [], levels = []
    const capture = pcmCapture(rate, {
      onAudio: data => events.push(new Int16Array(data)),
      onStop: commit => events.push(commit ? "commit" : "stop"),
      onLevel: level => levels.push(level),
    })
    return { ...capture, events, levels }
  }

  await t.test("quiet syllables, single-block pauses and sustained silence stream in exact 40 ms frames", () => {
    const { push, finish, events, levels } = recording(48000)
    const segments = [[40, 0], [10, 0.002], [10, 0], [20, 0.008], [120, 0.3], [2000, 0], [10, -0.003]]
    for (const [ms, value] of segments) push(new Float32Array(ms * 48).fill(value))
    assert.equal(events.length, 55)
    assert.ok(events.every(chunk => chunk.length === 640))
    assert.ok(levels.some(level => level > 0))
    finish(false)
    assert.equal(levels.at(-1), 0)
    assert.equal(events.pop(), "stop")
    assert.equal(events.at(-1).length, 160)
    assert.deepEqual(events.flatMap(chunk => [...chunk]),
      segments.flatMap(([ms, value]) => Array(ms * 16).fill(Math.round(value * 32768))))
  })

  await t.test("44.1 kHz fractional resampling is independent of callback boundaries and clamps PCM16", () => {
    const samples = Float32Array.from({ length: 44100 }, (_, i) => i < 441 ? 1 : i < 882 ? -1 : Math.sin(i))
    const whole = recording(44100), split = recording(44100)
    whole.push(samples)
    for (let i = 0; i < samples.length; i += 128) split.push(samples.subarray(i, i + 128))
    assert.deepEqual(split.events, whole.events)
    assert.equal(split.events.length, 25)
    assert.ok(split.events.every(chunk => chunk.byteLength === 1280))
    assert.equal(split.events[0][159], 32767)
    assert.equal(split.events[0][160], -32768)
    split.push(new Float32Array(441).fill(0.001))
    split.finish(true)
    assert.equal(split.events.at(-2).length, 160)
    assert.equal(split.events.at(-1), "commit")
  })

  await t.test("noise, partial and empty transcripts leave thinking and acting intact while audio flows", async t => {
    const { start, feed } = await mount(t)
    const socket = await start()
    for (const state of ["thinking", "acting"]) {
      await socket.receive({ type: "state", state, listen_state: "listening" })
      await socket.receive({ type: "notice", text: "整理文件" })
      const before = socket.sent.length
      await feed(40, 0.002)
      await feed(240, 0.5)
      await feed(800, 0)
      const frames = socket.sent.slice(before)
      assert.equal(frames.length, 27)
      assert.ok(frames.every(frame => frame instanceof ArrayBuffer && frame.byteLength === 1280))
      assert.equal(new Int16Array(frames[0])[0], 66)
      await socket.receive({ type: "transcript", text: "等", utterance_id: state })
      assert.match(bar().textContent, /等/)
      assert.ok(byName("Stop action"))
      await socket.receive({ type: "state", listen_state: "decoding" })
      assert.equal(byName("Live command").placeholder, "正在识别…")
      await socket.receive({ type: "transcript", empty: true, final: true, utterance_id: state })
      assert.doesNotMatch(bar().textContent, /等/)
      assert.equal(byName("Live command").placeholder, "Talk or type")
      assert.ok(byName("Stop action"))
      assert.match(bar().textContent, /整理文件/)
    }
    assert.deepEqual(socket.sent.filter(e => e.type === "audio_start"), [continuous])
    assert.equal(socket.sent.some(e => e.type === "interrupt"), false)
  })

  async function mount(t) {
    localStorage.removeItem(preference)
    const sockets = [], spoken = [], contexts = [], tracks = [], requests = [], recognizers = [], sources = []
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
      currentTime = 1
      destination = {}
      createGain() {
        const gain = {
          value: 1,
          cancelScheduledValues: t.mock.fn(),
          setTargetAtTime: t.mock.fn(value => { gain.value = value }),
          setValueAtTime: t.mock.fn(value => { gain.value = value }),
        }
        return this.volume = { gain, connect(output) { this.output = output }, disconnect() { this.output = null } }
      }
      createBuffer(channels, length, sampleRate) {
        assert.equal(channels, 1)
        const samples = new Float32Array(length)
        return { sampleRate, duration: length / sampleRate, getChannelData: () => samples }
      }
      createBufferSource() {
        const source = {
          connect(output) { this.output = output },
          start(time) { this.time = time },
          disconnect: t.mock.fn(), stop: t.mock.fn(),
        }
        sources.push(source)
        return source
      }
      close = t.mock.fn()
      constructor() { contexts.push(this) }
      createBiquadFilter() { throw new Error("unexpected speech filter") }
      createMediaStreamSource() { return { connect() {}, disconnect() {} } }
      createScriptProcessor() { return this.node = { connect() {}, disconnect() {} } }
    }
    const feed = (ms, value) => act(async () => {
      const { node, sampleRate } = contexts.findLast(ctx => ctx.node)
      const samples = new Float32Array(ms * sampleRate / 1000).fill(value)
      for (let i = 0; i < samples.length; i += 512) {
        node.onaudioprocess({ inputBuffer: { getChannelData: () => samples.subarray(i, i + 512) } })
      }
    })
    window.SpeechSynthesisUtterance = class { constructor(text) { this.text = text } }
    const synth = window.speechSynthesis = {
      speaking: false, getVoices: () => [{ lang: "en-GB" }, { lang: "zh-CN" }],
      speak(utterance) { this.speaking = true; spoken.push(utterance) },
      cancel: t.mock.fn(() => { synth.speaking = false }),
    }
    window.webkitSpeechRecognition = class {
      start() { recognizers.push(this); this.onstart() }
      abort = t.mock.fn()
      stop = t.mock.fn()
      result(transcript, isFinal) {
        return act(async () => this.onresult({ resultIndex: 0, results: [{ 0: { transcript }, isFinal }] }))
      }
    }
    const exit = t.mock.fn()
    const app = createRoot(find("#root"))
    const setCopilotHost = () => {}
    let connection
    const reset = t.mock.fn()
    function Harness() {
      const [status, setStatus] = useState("connected")
      connection = setStatus
      const [interactive, control] = useState(true)
      const [snipping, setSnipping] = useState(false)
      const vnc = { interactive, control, connection: status, getCanvas: () => canvas, setHost: host => { host?.append(canvas) } }
      return createElement(DesktopTheater, {
        stage: { running: true, vnc }, state: "running", setCopilotHost, snipping, setSnipping, exit, reset,
      })
    }
    await act(async () => app.render(createElement(Harness)))
    let mounted = true
    async function unmount() {
      if (mounted) await act(async () => app.unmount())
      mounted = false
    }
    t.after(unmount)
    assert.equal(sockets.length, 1)
    assert.equal(requests.length, 0)
    assert.equal(slot("live-bar"), null)
    assert.ok(bar().contains(byName("Live Voice")))
    assert.equal(slot("copilot-host"), null)
    async function start(asr = true, mic = true) {
      const socket = sockets.at(-1)
      assert.equal(socket.url, "wss://example.org/api/sandbox/live")
      await act(async () => socket.open())
      await socket.receive({ type: "state", state: "idle", asr_available: asr, vision_engine: "vision" })
      if (mic) await toggle()
      return socket
    }
    return {
      canvas, reset, connection: value => act(async () => connection(value)),
      sockets, synth, spoken, tracks, contexts, sources, requests, media, feed, exit, recognizers, start, unmount,
      resize(width) { rect = { ...rect, width }; resize.forEach(callback => callback()) },
    }
  }

  await t.test("before first permission, typing before socket open and voice share one session, Stop only cancels work", async t => {
    const { start, requests, contexts, tracks, sockets, spoken, unmount } = await mount(t)
    const command = byName("Live command")
    assert.equal(command.placeholder, "Talk or type")
    phase("ready")
    await act(async () => command.focus())
    phase("focused")
    await input(command, " 打开文件 ")
    phase("typing")
    await key(command, "Enter", { isComposing: true })
    assert.equal(command.value, " 打开文件 ")
    await key(command, "Enter")
    const socket = await start(true, false)
    assert.deepEqual(socket.sent, [{ type: "set_mode", hands_free: false, voice_out: false },
      { type: "utterance", text: "打开文件" }])
    assert.equal(command.value, "")
    await space(document)
    await release()
    assert.equal(requests.length, 0)
    await socket.receive({ type: "say", text: "silent" })
    assert.deepEqual(spoken, [])
    await toggle()
    assert.deepEqual(requests, [{ audio: controls }])
    assert.equal(sockets.length, 1)
    phase("focused")
    await socket.receive({ type: "error", message: "old" })
    await socket.receive({ type: "transcript", text: "打" })
    assert.equal(bar().textContent, "打")
    phase("typing")
    await socket.receive({ type: "transcript", text: "打开文件", final: true })
    await socket.receive({ type: "state", state: "thinking" })
    phase("launching")
    assert.match(bar().textContent, /打开文件/)
    await socket.receive({ type: "notice", text: "点击搜索框", step: 2, max_steps: 12 })
    assert.match(bar().textContent, /点击搜索框/)
    assert.doesNotMatch(bar().textContent, /2\/12/)
    await press(byName("Stop action"))
    assert.deepEqual(socket.sent.at(-1), { type: "interrupt", reason: "stop" })
    phase("focused")
    assert.equal(socket.readyState, 1)
    assert.equal(tracks[0].enabled, true)
    await unmount()
    assert.equal(socket.readyState, 3)
    assert.equal(socket.onmessage, null)
    assert.equal(contexts[0].close.mock.callCount(), 1)
    assert.equal(tracks[0].stop.mock.callCount(), 1)
  })

  await t.test("one launch for a multi-step goal, clean completions only, silent ask accepts or declines", async t => {
    const { start } = await mount(t)
    const socket = await start(true, false)
    t.mock.timers.enable({ apis: ["setTimeout"] })
    const tick = ms => act(async () => t.mock.timers.tick(ms))
    await socket.receive({ type: "state", state: "thinking" })
    phase("launching")
    await tick(480)
    await socket.receive({ type: "state", state: "acting" })
    await tick(100)
    phase("working")
    await socket.receive({ type: "notice", done: true, text: "已打开" })
    await socket.receive({ type: "state", state: "idle" })
    phase("completing")
    assert.match(bar().textContent, /已打开/)
    await tick(2200)
    phase("ready")
    assert.equal(bar().textContent, "")
    await socket.receive({ type: "state", state: "acting" })
    await socket.receive({ type: "state", state: "idle" })
    phase("ready")
    await socket.receive({ type: "state", state: "thinking" })
    await socket.receive({ type: "error", message: "failed" })
    await socket.receive({ type: "state", state: "idle" })
    phase("ready")
    assert.match(bar().textContent, /failed/)
    await socket.receive({ type: "notice", text: "继续" })
    assert.equal(bar().textContent, "继续")
    for (const approved of [true, false]) {
      await socket.receive({ type: "ask", ask_kind: "confirm", action_id: "42", text: "确认提交？" })
      phase("waiting")
      assert.match(byName("Confirm action").textContent, /确认提交？/)
      assert.match(byName("Confirm action").textContent, /说「确认」或「取消」/)
      await press(action(approved ? "确认" : "取消"))
      assert.deepEqual(socket.sent.at(-1), { type: "confirm", action_id: "42", approved })
      assert.equal(byName("Confirm action"), null)
    }
    await socket.receive({ type: "error", message: "确认已过期" })
    assert.match(bar().textContent, /确认已过期/)
    assert.equal(byName("Confirm action"), null)
    await socket.receive({ type: "state", state: "paused" })
    phase("waiting")
  })

  await t.test("clarification accepts typed and spoken answers, with just a dismiss button", async t => {
    const { start, feed } = await mount(t)
    const socket = await start()
    const ask = { type: "ask", ask_kind: "clarify", action_id: "where", text: "保存到哪里？" }
    await socket.receive(ask)
    const group = byName("Clarification")
    assert.match(group.textContent, /保存到哪里？直接说出或输入回答/)
    assert.equal(group.querySelectorAll("button").length, 1)
    assert.equal(action("确认"), undefined)
    assert.equal(action("取消"), undefined)
    await input(byName("Live command"), "桌面")
    await key(byName("Live command"), "Enter")
    assert.deepEqual(socket.sent.at(-1), { type: "utterance", text: "桌面" })
    assert.equal(byName("Clarification"), null)
    await socket.receive(ask)
    await feed(40, 0.003)
    await socket.receive({ type: "transcript", text: "文" })
    assert.ok(byName("Clarification"))
    await socket.receive({ type: "transcript", final: true, text: "文档" })
    assert.ok(byName("Clarification"))
    await socket.receive({ type: "state", state: "thinking" })
    assert.equal(byName("Clarification"), null)
    assert.equal(socket.sent.some(e => e.type === "interrupt" || e.type === "confirm"), false)
    await socket.receive(ask)
    await press(byName("Dismiss question"))
    assert.equal(byName("Clarification"), null)
    assert.deepEqual(socket.sent.at(-1), { type: "interrupt", reason: "esc" })
  })

  const drawing = { type: "canvas", mode: "replace", items: [
    { id: "one", kind: "box", color: "green", box: [50, 120, 850, 320] },
    { id: "two", kind: "circle", color: "orange", box: [100, 350, 780, 470] },
    { id: "three", kind: "arrow", color: "blue", from: [720, 600], to: [650, 440] },
    { id: "four", kind: "line", color: "red", from: [550, 260], to: [790, 260] },
    { id: "five", kind: "callout", anchor: [995, 995], text: "两个重点" },
  ] }
  const answer = { type: "reply", text: "这是屏幕上的回复", anchor: [100, 200, 500, 350], status: "answer" }
  const annotations = () => slot("desktop-annotations")
  const reply = () => byName("Desktop reply")

  const promptKey = "yumibot.live.voiceprintPromptDismissed"
  const discovery = /屏蔽周围人声 · 读一句话永久生效/
  const menu = () => key(byName("Computer actions"), "Enter")
  async function chooseVoiceprint(label) {
    await menu()
    const item = [...document.querySelectorAll('[role="menuitem"]')].find(node => node.textContent === label)
    assert.ok(item, label)
    await press(item)
  }
  function minimalistBar() {
    assert.equal(byName("Voiceprint lock"), null)
    assert.equal(bar().querySelector('[aria-haspopup="menu"]'), null)
    assert.deepEqual([...byName("Live Voice").parentElement.querySelectorAll("button")].map(b => b.ariaLabel),
      ["Live Voice", "Enable voice output", "Chat"])
  }
  const available = { type: "voiceprint", voiceprint_available: true }
  const locked = { type: "voiceprint", voiceprint_enrolled: true, voiceprint_enabled: true, voiceprint_enrolling: false }
  const guidance = /「你好小鱼，帮我打开今天的浏览器」/

  await t.test("first-time setup requires an active microphone and dismissal survives remounting", async t => {
    const first = await mount(t)
    const socket = await first.start(true, false)
    await socket.receive(available)
    assert.doesNotMatch(bar().textContent, discovery)
    minimalistBar()
    await toggle()
    assert.match(bar().textContent, discovery)
    await press(byName("关闭声纹设置提示"))
    assert.doesNotMatch(bar().textContent, discovery)
    assert.equal(localStorage.getItem(promptKey), "true")
    await first.unmount()
    const second = await mount(t)
    await (await second.start()).receive(available)
    assert.doesNotMatch(bar().textContent, discovery)
    localStorage.removeItem(promptKey)
  })

  await t.test("one-step setup clears stale notices and keeps the retry in the enrollment card", async t => {
    const { start } = await mount(t)
    const socket = await start()
    await socket.receive(available)
    await socket.receive({ type: "notice", text: "旧提示" })
    await press(action("设置"))
    assert.deepEqual(socket.sent.at(-1), { type: "voiceprint_enroll" })
    assert.doesNotMatch(bar().textContent, /旧提示|屏蔽周围人声/)
    assert.match(bar().textContent, /只需设置一次，请朗读：/)
    assert.match(bar().textContent, guidance)
    const status = () => bar().querySelector('[role="status"]').textContent
    assert.equal(status(), "正在聆听，读完自动完成…")
    const retry = "没听清，请完整朗读「你好小鱼，帮我打开今天的浏览器」"
    await socket.receive({ type: "notice", text: retry, done: false })
    assert.equal(status(), retry)
    assert.equal(bar().querySelectorAll('[role="status"]').length, 1)
    await press(byName("取消声纹录入"))
    assert.deepEqual(socket.sent.at(-1), { type: "voiceprint_toggle", enabled: false })
    assert.doesNotMatch(bar().textContent, guidance)
    await press(action("设置"))
    await socket.receive(locked)
    assert.doesNotMatch(bar().textContent, /屏蔽周围人声|朗读/)
    minimalistBar()
    assert.equal(localStorage.getItem(promptKey), "true")
    await socket.receive({ type: "voiceprint", voiceprint_enrolled: false, voiceprint_enabled: false })
    assert.doesNotMatch(bar().textContent, discovery)
  })

  await t.test("voiceprint is hidden without a model and one click starts capture and enrollment", async t => {
    const { start, requests, feed } = await mount(t)
    const socket = await start(true, false)
    minimalistBar()
    await socket.receive({ type: "voiceprint", voiceprint_available: false })
    assert.doesNotMatch(bar().textContent, discovery)
    await socket.receive(available)
    assert.doesNotMatch(bar().textContent, discovery)
    assert.equal(requests.length, 0)
    await socket.receive({ type: "state", state: "acting" })
    await socket.receive(drawing)
    await socket.receive(answer)
    await chooseVoiceprint("设置「只听我说话」")
    assert.deepEqual(requests, [{ audio: controls }])
    assert.equal(byName("Live Voice").getAttribute("aria-pressed"), "true")
    assert.deepEqual(socket.sent.slice(1), [
      { type: "set_mode", hands_free: true, voice_out: false }, { type: "voiceprint_enroll" }, continuous,
    ])
    assert.match(bar().textContent, guidance)
    assert.ok(byName("取消声纹录入"))
    await feed(160, 0.25)
    assert.ok(parseFloat(slot("waveform").firstElementChild.style.height) > 3)
    await socket.receive(locked)
    assert.doesNotMatch(bar().textContent, guidance)
    minimalistBar()
    assert.ok(byName("Stop action"))
    assert.match(annotations().textContent, /两个重点/)
    assert.equal(reply().textContent, answer.text)
    await socket.receive({ type: "voiceprint", voiceprint_available: false })
    minimalistBar()
  })

  await t.test("voiceprint menu pauses, resumes, recalibrates and clears without interrupting work", async t => {
    const { start, requests } = await mount(t)
    const socket = await start()
    await socket.receive({ type: "state", state: "acting" })
    await socket.receive({ ...locked, voiceprint_available: true })
    const before = socket.sent.length
    await chooseVoiceprint("只听我说话：已开启")
    await socket.receive({ type: "voiceprint", voiceprint_enabled: false })
    await chooseVoiceprint("只听我说话：已关闭")
    await socket.receive(locked)
    await chooseVoiceprint("重新录制声纹")
    assert.match(bar().textContent, guidance)
    await socket.receive(locked)
    await chooseVoiceprint("清除声纹")
    await socket.receive({ type: "voiceprint", voiceprint_enrolled: false, voiceprint_enabled: false })
    assert.ok(byName("Stop action"))
    assert.doesNotMatch(bar().textContent, discovery)
    assert.equal(requests.length, 1)
    assert.deepEqual(socket.sent.slice(before), [
      { type: "voiceprint_toggle", enabled: false }, { type: "voiceprint_toggle", enabled: true },
      { type: "voiceprint_enroll" }, { type: "voiceprint_clear" },
    ])
  })

  await t.test("canceling voiceprint enrollment leaves a pending desktop confirmation intact", async t => {
    localStorage.removeItem(promptKey)
    const { start } = await mount(t)
    const socket = await start()
    await socket.receive({ type: "ask", ask_kind: "confirm", action_id: "send", text: "确认发送吗？" })
    await socket.receive(available)
    assert.doesNotMatch(bar().textContent, discovery)
    const before = socket.sent.length
    await chooseVoiceprint("设置「只听我说话」")
    await socket.receive({ type: "voiceprint", voiceprint_enrolling: true })
    await press(byName("取消声纹录入"))
    assert.doesNotMatch(bar().textContent, guidance)
    assert.deepEqual(socket.sent.slice(before), [{ type: "voiceprint_enroll" }, { type: "voiceprint_toggle", enabled: false }])
    phase("waiting")
    assert.match(byName("Confirm action").textContent, /确认发送吗？/)
    await press(action("确认"))
    assert.deepEqual(socket.sent.at(-1), { type: "confirm", action_id: "send", approved: true })
  })

  await t.test("denied microphone permission cancels enrollment and allows a retry", async t => {
    const { start, media } = await mount(t)
    const socket = await start(true, false)
    await socket.receive(available)
    const getUserMedia = media.getUserMedia
    media.getUserMedia = async () => { throw new DOMException("Denied", "NotAllowedError") }
    await chooseVoiceprint("设置「只听我说话」")
    assert.match(bar().textContent, /Microphone access denied/)
    assert.doesNotMatch(bar().textContent, guidance)
    assert.equal(byName("Live Voice").getAttribute("aria-pressed"), "false")
    assert.deepEqual(socket.sent.at(-2), { type: "voiceprint_toggle", enabled: false })
    media.getUserMedia = getUserMedia
    await chooseVoiceprint("设置「只听我说话」")
    assert.match(bar().textContent, guidance)
    assert.doesNotMatch(bar().textContent, /Microphone access denied/)
  })

  await t.test("Space selects a voiceprint menu item without activating push-to-talk", async t => {
    const { start } = await mount(t)
    const socket = await start()
    await toggle()
    await socket.receive({ ...locked, voiceprint_available: true })
    const before = socket.sent.length
    await menu()
    await space(find('[role="menuitem"]'))
    await release()
    assert.deepEqual(socket.sent.slice(before), [{ type: "voiceprint_toggle", enabled: false }])
  })

  await t.test("ignored ambient speech preserves overlays and restores usable confirmation buttons", async t => {
    const { start } = await mount(t)
    const socket = await start()
    const ask = { type: "ask", ask_kind: "confirm", action_id: "send", text: "确认发送吗？" }
    await socket.receive(drawing)
    await socket.receive(answer)
    await socket.receive(ask)
    await socket.receive({ type: "transcript", final: true, text: "天气预报背景音" })
    assert.match(byName("Confirm action").textContent, /确认发送吗？/)
    assert.ok(action("确认") && action("取消"))
    await socket.receive({ type: "state", state: "thinking" })
    assert.equal(byName("Confirm action"), null)
    await socket.receive({ type: "state", state: "waiting" })
    await socket.receive(ask)
    phase("waiting")
    assert.match(byName("Confirm action").textContent, /确认发送吗？/)
    assert.match(annotations().textContent, /两个重点/)
    assert.equal(reply().textContent, answer.text)
    await press(action("确认"))
    assert.deepEqual(socket.sent.at(-1), { type: "confirm", action_id: "send", approved: true })
    assert.equal(byName("Confirm action"), null)
  })

  await t.test("idle, silence and time preserve both layers, with independent dismiss, Escape and new command", async t => {
    const { start, exit, resize } = await mount(t)
    const socket = await start(true, false)
    t.mock.timers.enable({ apis: ["setTimeout"] })
    const deliver = async () => {
      await socket.receive({ type: "state", state: "thinking" })
      await socket.receive(drawing)
      await socket.receive(answer)
      await socket.receive({ type: "state", state: "idle" })
      phase("completing")
      await act(async () => t.mock.timers.tick(4000))
      await socket.receive({ type: "state", state: "idle" })
      phase("ready")
      assert.equal(reply().textContent, answer.text)
      assert.match(annotations().textContent, /两个重点/)
    }
    const cleared = () => {
      assert.equal(reply(), null)
      assert.equal(annotations(), null)
    }
    await deliver()
    const paths = () => [...annotations().querySelectorAll("path[stroke]")].map(node => node.getAttribute("d"))
    const original = paths()
    assert.equal(original.length, 4)
    assert.equal(annotations().querySelectorAll("button").length, 1)
    await socket.receive({ type: "transcript", final: true, empty: true })
    await input(byName("Live command"), "  ")
    await key(byName("Live command"), "Enter")
    assert.equal(reply().textContent, answer.text)
    assert.deepEqual(paths(), original)
    await act(async () => resize(720))
    for (const layer of [annotations(), slot("desktop-reply")]) {
      assert.equal(layer.style.width, "720px")
      assert.equal(layer.style.top, "50px")
      assert.equal(layer.style.left, "10px")
    }
    assert.notDeepEqual(paths(), original)
    await press(byName("Dismiss annotations"))
    assert.equal(annotations(), null)
    assert.ok(reply())
    await press(byName("Dismiss reply"))
    cleared()
    await deliver()
    await escape()
    cleared()
    assert.equal(exit.mock.callCount(), 0)
    await deliver()
    await input(byName("Live command"), "继续")
    await key(byName("Live command"), "Enter")
    cleared()
    await deliver()
    await socket.receive({ type: "transcript", text: "下一步", final: true })
    assert.ok(annotations() && reply())
    await socket.receive({ type: "state", state: "thinking" })
    await socket.receive({ type: "state", state: "idle" }) // ignored
    assert.ok(annotations() && reply())
    phase("ready")
    await socket.receive({ type: "canvas", mode: "clear" })
    await socket.receive({ type: "reply", mode: "clear" })
    cleared()
  })

  await t.test("a reply beside the bottom-right target flips left and clears the command bar", async t => {
    const { start, canvas } = await mount(t)
    const socket = await start(true, false)
    const original = window.HTMLElement.prototype.getBoundingClientRect
    t.mock.method(window.HTMLElement.prototype, "getBoundingClientRect", function () {
      if (this.dataset.slot === "desktop-reply") return canvas.getBoundingClientRect()
      if (this === bar().parentElement) return { top: 570 }
      return original.call(this)
    })
    await socket.receive({ ...answer, anchor: [995, 990] })
    Object.defineProperties(reply(), { offsetWidth: { value: 210 }, offsetHeight: { value: 48 } })
    await act(async () => window.dispatchEvent(new Event("resize")))
    const left = parseFloat(reply().style.left), top = parseFloat(reply().style.top)
    assert.ok(left > 0 && left + 210 < 900 * 0.995)
    assert.ok(top > 0 && 50 + top + 48 < 570)
  })

  await t.test("only a delivered canvas or answer can complete on idle, and only once", async t => {
    const { start } = await mount(t)
    const socket = await start(true, false)
    t.mock.timers.enable({ apis: ["setTimeout"] })
    for (const event of [answer, drawing, { type: "canvas", mode: "clear" }]) {
      await socket.receive({ type: "state", state: "acting" })
      await socket.receive(event)
      await socket.receive({ type: "state", state: "idle" })
      phase(event.mode === "clear" ? "ready" : "completing")
      await act(async () => t.mock.timers.tick(3000))
      await socket.receive({ type: "state", state: "idle" })
      phase("ready")
    }
  })

  await t.test("drawings pass through, reply selection and passive cursor movement never take control", async t => {
    const { start, canvas } = await mount(t)
    const socket = await start(true, false)
    await socket.receive({ type: "state", state: "acting" })
    await socket.receive(drawing)
    await socket.receive({ ...answer, title: "示例回复", text: "可在目标旁直接解释\n也可配合箭头指引" })
    assert.ok(annotations().classList.contains("pointer-events-none"))
    assert.ok(annotations().querySelector("svg").classList.contains("pointer-events-none"))
    assert.ok(byName("Dismiss annotations").classList.contains("pointer-events-auto"))
    assert.ok(reply().classList.contains("pointer-events-auto"))
    const before = socket.sent.length
    const writeText = t.mock.fn(async () => {})
    Object.defineProperty(window.navigator, "clipboard", { value: { writeText }, configurable: true })
    t.after(() => { delete window.navigator.clipboard })
    await press(byName("Copy reply"))
    assert.equal(writeText.mock.calls[0].arguments[0], "示例回复\n可在目标旁直接解释\n也可配合箭头指引")
    await act(async () => {
      reply().dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }))
      window.getSelection().selectAllChildren(reply())
      reply().dispatchEvent(new Event("wheel", { bubbles: true }))
      canvas.dispatchEvent(new PointerEvent("pointermove", { bubbles: true }))
    })
    assert.match(window.getSelection().toString(), /也可配合箭头指引/)
    assert.equal(socket.sent.length, before)
    await act(async () => canvas.dispatchEvent(new Event("wheel", { bubbles: true })))
    assert.deepEqual(socket.sent.at(-1), { type: "interrupt", reason: "human_input" })
    assert.equal(annotations(), null)
    assert.ok(reply())
    await socket.receive({ type: "state", state: "idle" })
    phase("ready")
    await socket.receive(drawing)
    await act(async () => canvas.dispatchEvent(new Event("keydown", { bubbles: true })))
    assert.equal(annotations(), null)
    assert.ok(reply())
    await socket.receive(drawing)
    await press(byName("Snip"))
    assert.equal(reply(), null)
    await escape()
    assert.equal(annotations(), null)
    assert.ok(reply())
  })

  await t.test("replace caps at eight, clear only removes drawings, disconnected desktop retains neither layer", async t => {
    const { start, connection } = await mount(t)
    const socket = await start(true, false)
    await socket.receive(answer)
    await socket.receive(drawing)
    await socket.receive({ ...drawing, items: Array.from({ length: 9 }, (_, i) => ({ ...drawing.items[0], id: String(i) })) })
    assert.equal(annotations().querySelectorAll("path[stroke]").length, 8)
    assert.doesNotMatch(annotations().textContent, /两个重点/)
    await socket.receive({ type: "canvas", mode: "clear" })
    assert.equal(annotations(), null)
    assert.ok(reply())
    await socket.receive(drawing)
    await connection("disconnected")
    assert.equal(reply(), null)
    assert.equal(annotations(), null)
  })

  await t.test("incomplete notice, blocked answer, error and cancel cannot celebrate a provisional delivery", async t => {
    const { start } = await mount(t)
    const socket = await start(true, false)
    for (const result of [
      { type: "notice", done: false, text: "请继续", step: 12, max_steps: 12 },
      { type: "notice", text: "暂时停在这里", step: 12, max_steps: 12 },
      { ...answer, status: "blocked" },
      { type: "error", message: "failed" },
      null,
    ]) {
      await socket.receive({ type: "state", state: "acting" })
      await socket.receive(drawing)
      if (result) await socket.receive(result)
      else await press(byName("Stop action"))
      await socket.receive({ type: "state", state: "idle" })
      phase("ready")
      assert.doesNotMatch(bar().textContent, /已完成|12\/12/)
      if (result?.type === "notice") assert.equal(bar().textContent, result.text)
    }
  })

  await t.test("the draft stays editable across thinking and acting and can steer without a stop click", async t => {
    const { start } = await mount(t)
    const socket = await start(true, false)
    await socket.receive({ type: "state", state: "thinking" })
    const command = byName("Live command")
    assert.ok(!command.disabled)
    await act(async () => command.focus())
    await input(command, "改为")
    await socket.receive({ type: "state", state: "acting" })
    await socket.receive({ type: "notice", step: 2, max_steps: 12, text: "[2/12] 点击天气预报" })
    assert.equal(document.activeElement, command)
    assert.match(bar().textContent, /点击天气预报/)
    assert.doesNotMatch(bar().textContent, /2\/12/)
    await input(command, command.value + "上海")
    await key(command, "Enter")
    assert.deepEqual(socket.sent.slice(-2), [{ type: "interrupt", reason: "barge_in" }, { type: "utterance", text: "改为上海" }])
  })

  await t.test("HUD follows letterboxing and resizes, preserves cursor, hides on Snip and clears", async t => {
    const { start, resize } = await mount(t)
    const socket = await start()
    await socket.receive(click)
    assert.ok(hud().classList.contains("pointer-events-none"))
    assert.equal(hud().getAttribute("aria-hidden"), "true")
    assert.equal(hud().style.top, "50px")
    assert.equal(hud().style.width, "900px")
    await act(async () => resize(800))
    assert.equal(hud().style.width, "800px")
    const cursor = slot("hud-cursor")
    assert.equal(cursor.textContent, "")
    for (const node of [cursor, slot("hud-ripple")]) {
      assert.equal(node.style.left, "62.5%")
      assert.equal(node.style.top, "20.1%")
    }
    assert.ok(hud().querySelector("svg path[stroke]"))
    await socket.receive({ type: "hud", kind: "cursor", has_coords: true, y: 500 })
    assert.equal(slot("hud-cursor"), cursor)
    assert.equal(cursor.style.left, "0%")
    assert.equal(slot("hud-ripple"), null)
    for (const kind of ["scroll", "type_text", "press_key", "click"]) {
      await socket.receive({ type: "hud", kind, label: "操作" })
      assert.equal(slot("hud-cursor"), null)
      assert.equal(slot("hud-ripple"), null)
      assert.equal(hud().textContent, "")
    }
    await socket.receive({ type: "hud", kind: "highlight", has_coords: true, box: click.box })
    assert.ok(hud().querySelector("svg path"))
    assert.equal(slot("hud-cursor"), null)
    await socket.receive({ type: "hud", kind: "drag", x: 120, y: 200, to_x: 400, to_y: 600 })
    assert.equal(slot("hud-drag").querySelector("line").getAttribute("x2"), "40%")
    await press(byName("Snip"))
    assert.equal(socket.sent.at(-1).reason, "snip")
    assert.equal(hud(), null)
    await escape()
    assert.equal(hud(), null)
    await socket.receive(click)
    assert.ok(hud())
    await socket.receive({ type: "hud", kind: "clear" })
    assert.equal(hud(), null)
  })

  await t.test("idle VNC input invalidates desktop snapshots whenever the Live socket is open", async t => {
    const { start, canvas, sockets } = await mount(t)
    const dispatch = type => act(async () => canvas.dispatchEvent(new Event(type, { bubbles: true })))
    await dispatch("keydown")
    assert.deepEqual(sockets[0].sent, [])
    const socket = await start(true, false)
    for (const type of ["pointerdown", "keydown"]) {
      const before = socket.sent.length
      await dispatch(type)
      assert.deepEqual(socket.sent.slice(before), [{ type: "interrupt", reason: "human_input" }])
    }
  })

  await t.test("VNC input interrupts synchronously. Lock suppresses takeover, Escape yields before exiting", async t => {
    const { start, canvas, exit } = await mount(t)
    const socket = await start(true, false)
    await socket.receive({ type: "state", state: "acting" })
    await act(async () => {
      const before = socket.sent.length
      canvas.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, clientX: 100 }))
      canvas.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, clientX: 250 }))
      assert.equal(socket.sent.length, before)
    })
    for (const type of ["pointerdown", "mousedown", "wheel", "keydown"]) {
      await socket.receive({ type: "state", state: type === "wheel" ? "speaking" : "acting" })
      await socket.receive(click)
      const before = socket.sent.length
      await act(async () => {
        canvas.dispatchEvent(new Event(type, { bubbles: true }))
        assert.equal(socket.sent.length, before + 1)
        assert.deepEqual(socket.sent.at(-1), { type: "interrupt", reason: "human_input" })
      })
      assert.equal(hud(), null)
      phase("ready")
    }
    await press(byName("View Only"))
    await socket.receive({ type: "state", state: "thinking" })
    await act(async () => canvas.dispatchEvent(new MouseEvent("mousedown", { bubbles: true })))
    phase("launching")
    await escape()
    assert.equal(socket.sent.at(-1).reason, "esc")
    assert.equal(exit.mock.callCount(), 0)
    await escape()
    assert.equal(exit.mock.callCount(), 1)
  })

  await t.test("Stop, Escape and desktop takeover interrupt synchronously without restarting hands-free", async t => {
    const { start, canvas, feed } = await mount(t)
    const socket = await start()
    for (const [reason, dispatch] of [
      ["stop", () => byName("Stop action").click()],
      ["esc", () => document.activeElement.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }))],
      ["human_input", () => canvas.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }))],
    ]) {
      await socket.receive({ type: "state", state: "acting" })
      await feed(40, 0.1)
      const before = socket.sent.length
      await act(async () => {
        dispatch()
        assert.deepEqual(socket.sent.slice(before), [{ type: "interrupt", reason }])
      })
      await feed(40, 0.001)
      assert.equal(socket.sent.at(-1).byteLength, 1280)
    }
    assert.deepEqual(socket.sent.filter(e => e.type === "audio_start"), [continuous])
  })

  const chunk = { type: "audio", generation: 4, audio_pcm16_b64: Buffer.from([0, 128, 0, 0, 255, 127, 0, 64]).toString("base64") }

  await t.test("realtime defaults to voice on, sends mic PCM during playback and honors explicit mute", async t => {
    const { start, feed, spoken, contexts, sources, recognizers } = await mount(t)
    const socket = await start()
    const realtime = { type: "state", realtime_active: true, asr_available: true }
    await socket.receive(realtime)
    assert.deepEqual(socket.sent.at(-1), { type: "set_mode", hands_free: true, voice_out: true })
    await socket.receive({ type: "say", text: "收到" })
    assert.deepEqual(spoken, [])
    assert.equal(byName("Stop action"), null)
    assert.equal(contexts.length, 1)
    await socket.receive(chunk)
    await socket.receive({ type: "state", state: "idle" })
    await socket.receive({ type: "say", text: "继续" })
    assert.deepEqual(spoken, [])
    assert.ok(byName("Stop action"))
    const sent = socket.sent.length
    await feed(80, 0.5)
    assert.deepEqual(socket.sent.slice(sent).map(frame => frame.byteLength), [1280, 1280])
    assert.equal(recognizers.length, 0)
    await press(byName("Disable voice output"))
    assert.equal(sources[0].stop.mock.callCount(), 1)
    assert.equal(byName("Stop action"), null)
    assert.equal(socket.sent.at(-1).voice_out, false)
    await socket.receive(realtime)
    await socket.receive({ type: "state", realtime_active: false, asr_available: true })
    await socket.receive(realtime)
    await socket.receive(chunk)
    assert.equal(sources.length, 1)
    await press(byName("Enable voice output"))
    await socket.receive(chunk)
    assert.equal(sources.length, 2)
    assert.deepEqual(socket.sent.filter(e => e.type === "audio_start"), [continuous])
  })

  await t.test("realtime ASR outages pause PCM and stay unavailable across parked states until explicit recovery", async t => {
    const { start, spoken, recognizers, sources, tracks, feed } = await mount(t)
    const socket = await start()
    await socket.receive({ type: "state", realtime_active: true, asr_available: false })
    assert.equal(tracks[0].enabled, false)
    assert.equal(socket.sent.filter(event => event.type === "audio_stop").length, 1)
    const before = socket.sent.length
    await feed(80, 0.5)
    assert.equal(socket.sent.length, before)
    for (const listen_state of ["listening", "off"]) {
      await socket.receive({ type: "state", state: "idle", listen_state })
      await socket.receive({ type: "say", text: "收到" })
      assert.equal(byName("Live command").placeholder, "语音识别不可用")
      assert.ok(byName("Disable voice output"))
      assert.deepEqual(spoken, [])
      assert.equal(recognizers.length, 0)
    }
    await socket.receive(chunk)
    assert.equal(sources.length, 1)
    await socket.receive({ type: "state", asr_available: true })
    assert.equal(tracks[0].enabled, true)
    assert.deepEqual(socket.sent.at(-1), continuous)
    await feed(40, 0.5)
    assert.equal(socket.sent.at(-1).byteLength, 1280)
  })

  await t.test("a cold realtime gate starts neither microphone nor browser dictation until ready", async t => {
    const { sockets: [socket], requests, recognizers } = await mount(t)
    await act(async () => socket.open())
    await socket.receive({ type: "state", realtime_active: true, asr_available: false, listen_state: "listening" })
    await toggle()
    await socket.receive({ type: "state", realtime_active: true })
    assert.equal(byName("Live command").placeholder, "语音识别不可用")
    assert.equal(requests.length, 0)
    assert.equal(recognizers.length, 0)
    await socket.receive({ type: "state", asr_available: true })
    assert.equal(requests.length, 1)
    assert.deepEqual(socket.sent.at(-1), continuous)
  })

  await t.test("voiceprint lock and realtime mode abort browser dictation even mid-phrase", async t => {
    const { start, recognizers } = await mount(t)
    const socket = await start(false)
    await recognizers[0].result("旧", false)
    await socket.receive(locked)
    assert.equal(recognizers[0].abort.mock.callCount(), 1)
    assert.equal(byName("Live command").placeholder, "语音识别不可用")
    await recognizers[0].result("旧", true)
    await socket.receive({ type: "voiceprint", voiceprint_enabled: false })
    await recognizers[1].result("旧", false)
    await socket.receive({ type: "state", realtime_active: true, asr_available: false })
    assert.equal(recognizers[1].abort.mock.callCount(), 1)
    await recognizers[1].result("旧", true)
    assert.equal(socket.sent.some(event => event.type === "utterance"), false)
    assert.equal(recognizers.length, 2)
  })

  await t.test("duck and resume ramp already scheduled audio and clear restores unity immediately", async t => {
    const { start, contexts, sources } = await mount(t)
    const socket = await start(true, false)
    await socket.receive({ type: "state", realtime_active: true })
    await socket.receive(chunk)
    await socket.receive(chunk)
    const { volume } = contexts[0]
    assert.ok(sources.every(source => source.output === volume))
    assert.equal(volume.output, contexts[0].destination)
    const { gain } = volume
    await socket.receive({ type: "audio_duck" })
    assert.deepEqual(gain.setTargetAtTime.mock.calls[0].arguments, [0.18, 1, 0.01])
    await socket.receive({ type: "audio_resume" })
    assert.deepEqual(gain.setTargetAtTime.mock.calls[1].arguments, [1, 1, 0.01])
    assert.ok(sources.every(source => source.stop.mock.callCount() === 0))
    await socket.receive({ type: "audio_duck" })
    await socket.receive({ type: "audio_clear", generation: 5 })
    assert.equal(gain.cancelScheduledValues.mock.callCount(), 4)
    assert.deepEqual(gain.setValueAtTime.mock.calls.at(-1).arguments, [1, 1])
    await socket.receive({ ...chunk, generation: 5 })
    assert.equal(sources[2].output, volume)
    assert.equal(gain.value, 1)
  })

  await t.test("PCM16-LE uses one jitter lead, drains on done and clears stale generations immediately", async t => {
    const { start, contexts, sources, unmount } = await mount(t)
    const socket = await start(true, false)
    await socket.receive({ type: "state", realtime_active: true })
    await socket.receive(chunk)
    await socket.receive({ ...chunk, sample_rate: 16000 })
    const [first, second] = sources
    assert.equal(first.output.output, contexts[0].destination)
    assert.equal(first.buffer.sampleRate, 24000)
    assert.deepEqual([...first.buffer.getChannelData(0)], [-1, 0, 32767 / 32768, 0.5])
    assert.equal(first.time, 1.06)
    assert.equal(second.time, first.time + 4 / 24000)
    assert.equal(second.buffer.sampleRate, 16000)
    await socket.receive({ type: "audio", generation: 4, done: true })
    await act(async () => first.onended())
    assert.ok(byName("Stop action"))
    await act(async () => second.onended())
    assert.equal(byName("Stop action"), null)

    await socket.receive(chunk)
    await socket.receive(chunk)
    await act(async () => {
      socket.onmessage({ data: JSON.stringify({ type: "audio_clear", generation: 6 }) })
      for (const source of sources.slice(2)) assert.equal(source.stop.mock.callCount(), 1)
    })
    assert.equal(byName("Stop action"), null)
    await socket.receive({ type: "audio_clear", generation: 5 })
    const decode = t.mock.method(globalThis, "atob")
    await socket.receive({ ...chunk, generation: 5 })
    assert.equal(decode.mock.callCount(), 0)
    contexts[0].currentTime = 2
    await socket.receive({ ...chunk, generation: 6 })
    assert.equal(sources[4].time, 2.06)
    await socket.receive({ type: "audio", generation: 4, done: true })
    await act(async () => sources[4].onended())
    assert.ok(byName("Stop action"))
    await socket.receive({ type: "audio", generation: 6, done: true })
    assert.equal(byName("Stop action"), null)
    await socket.receive({ ...chunk, generation: 7, done: true })
    await unmount()
    assert.equal(sources[5].stop.mock.callCount(), 1)
    assert.equal(contexts[0].close.mock.callCount(), 1)
  })

  function loopback(t) {
    const peers = [], track = { stop: t.mock.fn() }
    const destination = { stream: { getTracks: () => [track] } }
    window.AudioContext.prototype.createMediaStreamDestination = () => destination
    t.mock.method(window.HTMLMediaElement.prototype, "play", async () => {})
    window.RTCPeerConnection = class {
      constructor() { peers.push(this) }
      addTrack = t.mock.fn()
      addIceCandidate = t.mock.fn(async () => {})
      async createOffer() { return { type: "offer" } }
      async createAnswer() { return { type: "answer" } }
      async setLocalDescription(desc) { this.local = desc }
      async setRemoteDescription(desc) { this.remote = desc }
      close = t.mock.fn()
    }
    t.after(() => { delete window.RTCPeerConnection })
    return { peers, destination, track }
  }

  await t.test("local WebRTC waits for playout and ICE, then releases peers, stream and element on close", async t => {
    const { start, sources, contexts, unmount } = await mount(t)
    const { peers, destination, track } = loopback(t)
    const socket = await start(true, false)
    await socket.receive({ type: "state", realtime_active: true })
    await socket.receive(chunk)
    await socket.receive({ ...chunk, done: true })
    assert.equal(peers.length, 2)
    const [sender, receiver] = peers
    assert.deepEqual(sender.addTrack.mock.calls[0].arguments, [track, destination.stream])
    assert.equal(sender.local.type, "offer")
    assert.equal(receiver.remote, sender.local)
    assert.equal(receiver.local.type, "answer")
    assert.equal(sender.remote, receiver.local)
    sender.onicecandidate({ candidate: "a" })
    receiver.onicecandidate({ candidate: "b" })
    assert.deepEqual(receiver.addIceCandidate.mock.calls[0].arguments, ["a"])
    assert.deepEqual(sender.addIceCandidate.mock.calls[0].arguments, ["b"])
    const audio = find("audio"), remote = {}
    assert.ok(audio.autoplay && audio.hidden)
    await act(async () => receiver.ontrack({ streams: [remote] }))
    assert.equal(audio.srcObject, remote)
    assert.equal(sources.length, 0)
    receiver.connectionState = "connected"
    receiver.onconnectionstatechange()
    assert.equal(sources.length, 2)
    assert.equal(sources[0].output.output, destination)
    assert.equal(sources[1].time, sources[0].time + sources[0].buffer.duration)
    await unmount()
    assert.ok(sources.every(source => source.stop.mock.callCount() === 1))
    assert.ok(peers.every(peer => peer.close.mock.callCount() === 1))
    assert.equal(track.stop.mock.callCount(), 1)
    assert.equal(audio.srcObject, null)
    assert.equal(find("audio"), null)
    assert.equal(contexts[0].close.mock.callCount(), 1)
  })

  async function connectReceiver(receiver) {
    receiver.connectionState = "connected"
    receiver.onconnectionstatechange()
    await act(async () => receiver.ontrack({ streams: [{}] }))
  }

  await t.test("clear resets the playback cursor but keeps the WebRTC pair and gain until close", async t => {
    const { sources, contexts } = await mount(t)
    const { peers, destination, track } = loopback(t)
    const player = createAudioPlayer()
    player.setDucked(true)
    player.enqueue(chunk.audio_pcm16_b64)
    player.enqueue(chunk.audio_pcm16_b64)
    await connectReceiver(peers[1])
    const audio = find("audio"), volume = contexts[0].volume
    assert.equal(volume.output, destination)
    assert.equal(volume.gain.value, 0.18)
    player.clear()
    assert.equal(sources.length, 2)
    assert.ok(sources.every(source => source.stop.mock.callCount() === 1 && source.disconnect.mock.callCount() === 1))
    assert.equal(track.stop.mock.callCount(), 0)
    assert.equal(contexts[0].close.mock.callCount(), 0)
    assert.equal(volume.gain.value, 1)
    player.enqueue(chunk.audio_pcm16_b64)
    assert.equal(sources[2].time, sources[0].time)
    assert.equal(sources[2].output, volume)
    assert.equal(contexts.length, 1)
    assert.equal(find("audio"), audio)
    assert.equal(peers.length, 2)
    assert.ok(peers.every(peer => peer.close.mock.callCount() === 0))
    player.close()
    assert.ok(peers.every(peer => peer.close.mock.callCount() === 1))
    assert.equal(track.stop.mock.callCount(), 1)
    assert.equal(contexts[0].close.mock.callCount(), 1)
    assert.equal(find("audio"), null)
  })

  await t.test("peer failure reroutes buffered sources and the next turn rebuilds the loopback", async t => {
    const { sources, contexts } = await mount(t)
    const { peers, destination } = loopback(t)
    const player = createAudioPlayer()
    player.enqueue(chunk.audio_pcm16_b64)
    await connectReceiver(peers[1])
    const volume = sources[0].output
    peers[0].connectionState = "failed"
    peers[0].onconnectionstatechange()
    assert.equal(volume.output, contexts[0].destination)
    assert.equal(sources[0].stop.mock.callCount(), 0)
    assert.ok(peers.every(peer => peer.close.mock.callCount() === 1))
    player.clear()
    player.enqueue(chunk.audio_pcm16_b64)
    assert.equal(peers.length, 4)
    await connectReceiver(peers[3])
    assert.equal(sources[1].output, volume)
    assert.equal(volume.output, destination)
    player.clear()
    peers[3].connectionState = "closed"
    player.enqueue(chunk.audio_pcm16_b64)
    assert.equal(peers.length, 6)
    player.close()
    assert.ok(peers.every(peer => peer.close.mock.callCount() === 1))
  })

  await t.test("flush during WebRTC setup discards pending PCM and rejected playout falls back to direct audio", async t => {
    const { sources, contexts } = await mount(t)
    const { peers } = loopback(t)
    const changes = []
    const player = createAudioPlayer({ onPlaying: value => changes.push(value) })
    player.enqueue(chunk.audio_pcm16_b64)
    const audio = find("audio")
    player.flush(1)
    assert.equal(find("audio"), audio)
    assert.equal(sources.length, 0)
    player.enqueue(chunk.audio_pcm16_b64, 24000, 1)
    player.finish(1)
    window.HTMLMediaElement.prototype.play.mock.mockImplementation(async () => { throw new Error("autoplay denied") })
    assert.equal(peers.length, 2)
    await act(async () => peers[1].ontrack({ streams: [{}] }))
    assert.ok(peers.every(peer => peer.close.mock.callCount() === 1))
    assert.equal(find("audio"), null)
    assert.equal(sources.length, 1)
    assert.equal(sources[0].output.output, contexts[0].destination)
    sources[0].onended()
    assert.deepEqual(changes, [true, false, true, false])
    player.stop()
    player.stop()
    player.enqueue(chunk.audio_pcm16_b64, 24000, 2)
    assert.equal(sources.length, 1)
    assert.equal(contexts[0].close.mock.callCount(), 1)
  })

  await t.test("Stop, Escape and typed barge-in flush native speech and legacy mode stays opt-in", async t => {
    const { start, sources, spoken } = await mount(t)
    const socket = await start(true, false)
    await socket.receive(chunk)
    assert.equal(sources.length, 0)
    await socket.receive({ type: "state", realtime_active: true })
    let generation = 4
    for (const [reason, dispatch] of [
      ["stop", () => press(byName("Stop action"))],
      ["esc", escape],
      ["barge_in", async () => {
        const command = byName("Live command")
        await input(command, "暂停")
        await key(command, "Enter")
      }],
    ]) {
      await socket.receive({ ...chunk, generation })
      await dispatch()
      assert.equal(socket.sent.findLast(e => e.type === "interrupt").reason, reason)
      await socket.receive({ ...chunk, generation }) // in flight before the server sees the interrupt
      assert.equal(sources.at(-1).stop.mock.callCount(), 1)
      generation++
    }
    await socket.receive({ type: "state", realtime_active: false })
    await socket.receive({ type: "say", text: "silent again" })
    assert.deepEqual(spoken, [])
    await press(byName("Enable voice output"))
    await socket.receive({ type: "say", text: "Ready" })
    assert.equal(spoken[0].text, "Ready")
  })

  await t.test("voice output gates speaker bleed, manual interrupts remain immediate", async t => {
    const { start, feed, spoken, synth, canvas } = await mount(t)
    const socket = await start()
    await press(byName("Enable voice output"))
    synth.speaking = true
    const before = socket.sent.length
    await feed(240, 0.2)
    assert.equal(socket.sent.length, before)
    synth.speaking = false
    await socket.receive({ type: "say", text: "收到" })
    assert.equal(spoken[0].voice.lang, "zh-CN")
    const count = socket.sent.length
    await feed(120, 0.5)
    assert.equal(socket.sent.length, count)
    assert.equal(synth.speaking, true)
    await act(async () => canvas.dispatchEvent(new MouseEvent("mousedown", { bubbles: true })))
    assert.equal(synth.speaking, false)
    assert.equal(socket.sent.at(-1).reason, "human_input")
    await socket.receive({ type: "say", text: "Ready" })
    assert.equal(spoken[1].voice.lang, "en-GB")
    synth.speaking = false
    await act(async () => spoken[1].onend())
    const resume = socket.sent.length
    await feed(240, 0.2)
    assert.equal(socket.sent[resume].byteLength, 1280)
    assert.deepEqual(socket.sent.filter(e => e.type === "audio_start"), [continuous])
    await socket.receive({ type: "say", text: "暂停" })
    await press(byName("Stop action"))
    assert.equal(synth.speaking, false)
    assert.equal(socket.sent.at(-1).reason, "stop")
    await socket.receive({ type: "say", text: "继续" })
    await input(byName("Live command"), "改成上海")
    await key(byName("Live command"), "Enter")
    assert.equal(synth.speaking, false)
    assert.equal(socket.sent.at(-1).text, "改成上海")
    await socket.receive({ type: "say", text: "取消" })
    await press(byName("Disable voice output"))
    assert.equal(synth.speaking, false)
    assert.equal(socket.sent.at(-1).voice_out, false)
  })

  await t.test("mute flushes then stops without interrupting, Space commits a short phrase on release or blur", async t => {
    const { start, feed, tracks, canvas } = await mount(t)
    const socket = await start()
    assert.deepEqual(socket.sent.at(-1), continuous)
    await socket.receive({ type: "state", state: "acting" })
    await feed(50, 0.002)
    await act(async () => {
      byName("Live Voice").focus()
      byName("Live Voice").dispatchEvent(new MouseEvent("click", { bubbles: true, detail: 1 }))
    })
    assert.equal(document.activeElement, bar())
    assert.equal(socket.sent.at(-4).byteLength, 1280)
    assert.equal(socket.sent.at(-3).byteLength, 320)
    assert.deepEqual(socket.sent.at(-2), { type: "audio_stop" })
    assert.equal(socket.sent.at(-1).hands_free, false)
    assert.ok(byName("Stop action"))
    assert.equal(socket.sent.some(e => e.type === "interrupt"), false)
    await socket.receive({ type: "state", state: "idle" })
    const count = socket.sent.length
    await space(byName("Live Voice"))
    const text = document.createElement("textarea")
    bar().append(text)
    await space(byName("Live command"))
    await space(text)
    assert.equal(socket.sent.length, count)
    const takeover = { type: "interrupt", reason: "human_input" }
    await space(canvas)
    await feed(120, 0.5)
    assert.equal(tracks[0].enabled, false)
    assert.deepEqual(socket.sent.slice(count), [takeover])
    await socket.receive({ type: "state", state: "acting" })
    await space(document.activeElement)
    assert.equal(tracks[0].enabled, true)
    const { utterance_id } = socket.sent.at(-1)
    assert.ok(utterance_id)
    assert.deepEqual(socket.sent.at(-1), { type: "audio_start", mode: "single", utterance_id, sample_rate: 16000 })
    await feed(10, 0.003)
    await release()
    assert.equal(tracks[0].enabled, false)
    assert.equal(socket.sent.at(-2).byteLength, 320)
    assert.deepEqual(socket.sent.at(-1), { type: "audio_commit", utterance_id })
    await socket.receive({ type: "transcript", final: true, empty: true, utterance_id })
    await space(document)
    await act(async () => window.dispatchEvent(new Event("blur")))
    assert.equal(tracks[0].enabled, false)
    assert.equal(socket.sent.at(-1).type, "audio_commit")
    await toggle()
    assert.deepEqual(socket.sent.filter(e => e.type === "audio_start" && e.mode === "continuous"), [continuous, continuous])
    assert.ok(byName("Stop action"))
    assert.deepEqual(socket.sent.filter(e => e.type === "interrupt"), [takeover])
  })

  await t.test("offline ASR uses browser interim and final results, never sends PCM, cleans up on unmount", async t => {
    const { start, requests, recognizers, unmount, synth } = await mount(t)
    const socket = await start(false)
    const [recognition] = recognizers
    assert.equal(recognition.lang, "zh-CN")
    assert.ok(recognition.continuous && recognition.interimResults)
    assert.equal(requests.length, 0)
    await socket.receive({ type: "state", listen_state: "unavailable", asr_available: false })
    assert.equal(byName("Live command").placeholder, "浏览器听写中")
    await socket.receive({ type: "state", state: "thinking" })
    await act(async () => recognition.onspeechstart())
    await recognition.result("列", false)
    assert.match(bar().textContent, /列/)
    assert.ok(byName("Stop action"))
    assert.deepEqual(socket.sent.filter(event => event.type !== "set_mode"), [])
    await socket.receive({ type: "state", asr_available: false })
    assert.equal(recognizers.length, 1)
    await recognition.result("列出文件", true)
    assert.deepEqual(socket.sent.at(-1), { type: "utterance", text: "列出文件" })
    await socket.receive({ type: "say", text: "OK" })
    await unmount()
    assert.equal(socket.readyState, 3)
    assert.equal(synth.speaking, false)
    assert.equal(recognition.abort.mock.callCount(), 1)
    await recognition.result("stale", true)
    assert.equal(socket.sent.at(-1).reason, "disconnect")
  })

  for (const fallback of [true, false]) {
    await t.test(`continuous PCM resumes after audio_stop with browser recognition ${fallback ? "available" : "missing"}`, async t => {
      const { start, tracks, feed, recognizers, sockets } = await mount(t)
      if (!fallback) delete window.webkitSpeechRecognition
      const socket = await start()
      await feed(40, 0.25)
      assert.equal(socket.sent.at(-1).byteLength, 1280)
      await socket.receive({ type: "state", state: "idle", listen_state: "unavailable", asr_available: false })
      assert.deepEqual(socket.sent.at(-1), { type: "audio_stop" })
      assert.equal(tracks[0].enabled, false)
      const stopped = socket.sent.length
      await socket.receive({ type: "state", state: "idle", listen_state: "off" })
      await feed(40, 0.25)
      assert.equal(socket.sent.length, stopped)
      if (fallback) assert.equal(recognizers.length, 1)
      else assert.match(bar().textContent, /Speech recognition unavailable/)
      await socket.receive({ type: "state", state: "idle", listen_state: "off", asr_available: true })
      await socket.receive({ type: "state", state: "idle", listen_state: "listening", asr_available: true })
      assert.deepEqual(socket.sent.slice(stopped), [continuous])
      if (fallback) assert.equal(recognizers[0].abort.mock.callCount(), 1)
      assert.equal(tracks[0].enabled, true)
      assert.equal(sockets.length, 1)
      assert.doesNotMatch(bar().textContent, /unavailable/)
      await feed(40, 0.25)
      assert.equal(socket.sent.at(-1).byteLength, 1280)
    })
  }

  await t.test("ASR recovery checks only reassert mode when idle and wait for the current browser phrase", async t => {
    const { start, recognizers, tracks, feed } = await mount(t)
    let retry
    t.mock.method(window, "setInterval", (fn, ms) => { assert.equal(ms, 5000); retry = fn; return 1 })
    const socket = await start()
    await feed(240, 0.5)
    await socket.receive({ type: "transcript", text: "旧", utterance_id: "dropped" })
    await socket.receive({ type: "state", asr_available: false })
    assert.equal(bar().textContent, "")
    assert.equal(tracks[0].enabled, false)
    const [browser] = recognizers
    const before = socket.sent.length
    await socket.receive({ type: "state", state: "acting" })
    retry()
    await socket.receive({ type: "ask", action_id: "42", text: "确认？" })
    retry()
    assert.equal(socket.sent.length, before)
    await socket.receive({ type: "state", state: "idle" })
    retry()
    assert.deepEqual(socket.sent.slice(before), [{ type: "set_mode", hands_free: true, voice_out: false }])
    await browser.result("往下", false)
    await socket.receive({ type: "state", asr_available: true })
    await socket.receive({ type: "transcript", text: "旧", utterance_id: "dropped" })
    assert.equal(bar().textContent, "往下")
    assert.equal(tracks[0].enabled, false)
    await feed(240, 0.5)
    assert.equal(socket.sent.length, before + 1)
    await browser.result("往下滚", true)
    assert.equal(browser.abort.mock.callCount(), 1)
    assert.equal(tracks[0].enabled, true)
    await browser.result("往下滚", true)
    assert.deepEqual(socket.sent.slice(before + 1), [{ type: "utterance", text: "往下滚" }, continuous])
    await feed(40, 0.001)
    assert.equal(socket.sent.at(-1).byteLength, 1280)
  })

  await t.test("browser interim results without speechstart preserve the turn and hand off on end", async t => {
    const { start, recognizers, tracks } = await mount(t)
    const socket = await start(false)
    const [browser] = recognizers
    await browser.result("停", true)
    await socket.receive({ type: "state", state: "acting" })
    await browser.result("返", false)
    await browser.result("返回", false)
    assert.ok(byName("Stop action"))
    assert.equal(socket.sent.some(e => e.type === "interrupt" || e.type === "audio_start"), false)
    await socket.receive({ type: "state", asr_available: true })
    assert.equal(tracks.length, 0)
    await act(async () => browser.onend())
    assert.equal(tracks[0].enabled, true)
    assert.ok(byName("Stop action"))
    assert.doesNotMatch(bar().textContent, /返回/)
    await browser.result("返回", true)
    assert.deepEqual(socket.sent.filter(e => e.type === "utterance").map(e => e.text), ["停"])
  })

  await t.test("mic reactivation uses browser ASR without interrupting an action or confirmation", async t => {
    const { start, recognizers, tracks } = await mount(t)
    const socket = await start(false, false)
    const probes = () => socket.sent.filter(event => event.type === "audio_start")
    await socket.receive({ type: "state", state: "acting" })
    await toggle()
    await toggle()
    await socket.receive({ type: "ask", action_id: "42", text: "确认？" })
    await toggle()
    assert.equal(probes().length, 0)
    await toggle()
    await socket.receive({ type: "state", state: "idle" })
    await toggle()
    assert.equal(probes().length, 0)
    const browser = recognizers.at(-1)
    await socket.receive({ type: "state", asr_available: true })
    assert.equal(browser.abort.mock.callCount(), 1)
    assert.equal(tracks[0].enabled, true)
    await browser.result("stale", true)
    assert.equal(socket.sent.some(event => event.type === "utterance"), false)
  })

  await t.test("the inline AudioWorklet streams mono frames and releases its module and port", async t => {
    const { start, contexts, unmount } = await mount(t)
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
    assert.equal(socket.sent.at(-1).byteLength, 1280)
    assert.equal(new Int16Array(socket.sent.at(-1))[0], 8192)
    await unmount()
    assert.equal(port.close.mock.callCount(), 1)
  })

  await t.test("an ASR outage switches to browser push-to-talk and keeps its final result on release", async t => {
    const { start, recognizers, feed } = await mount(t)
    const socket = await start()
    await feed(240, 0.75)
    await socket.receive({ type: "state", state: "listening", asr_available: false })
    await press(byName("Live Voice"))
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
    await socket.receive({ type: "state", state: "acting" })
    await press(byName("Stop action"))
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
    await input(byName("Live command"), "继续")
    await key(byName("Live command"), "Enter")
    assert.equal(socket.sent.at(-1).text, "继续")
    assert.equal(bar().textContent, "")
    delete window.webkitSpeechRecognition
    await socket.receive({ type: "state", asr_available: false })
    await toggle()
    assert.match(bar().textContent, /Speech recognition unavailable/)
  })

  await t.test("a dropped Live socket retries without a permission prompt or stale error", async t => {
    const { start, requests, sockets } = await mount(t)
    const old = await start(true, false)
    const schedule = window.setTimeout.bind(window)
    let retry
    t.mock.method(window, "setTimeout", (fn, ms, ...args) => {
      if (ms !== 1500) return schedule(fn, ms, ...args)
      retry = fn
      return 0
    })
    await act(async () => old.onclose())
    assert.match(bar().textContent, /disconnected/)
    assert.equal(byName("Live command").placeholder, "正在重连云电脑…")
    assert.ok(!byName("Live command").classList.contains("placeholder:text-transparent"))
    await act(async () => retry())
    const socket = await start(true, false)
    assert.equal(sockets.length, 2)
    assert.equal(requests.length, 0)
    assert.equal(bar().textContent, "")
    assert.equal(byName("Live command").placeholder, "Talk or type")
    assert.equal(socket.sent[0].voice_out, false)
  })

  await t.test("the command capsule shows VNC reconnection and restores the draft when Live resumes", async t => {
    const { start, connection } = await mount(t)
    await start(true, false)
    const command = byName("Live command")
    await input(command, "打开文件")
    for (const state of ["disconnected", "connecting"]) {
      await connection(state)
      assert.ok(command.disabled)
      assert.equal(command.value, "")
      assert.equal(command.placeholder, "正在重连云电脑…")
    }
    await connection("connected")
    await start(true, false)
    assert.equal(command.disabled, false)
    assert.equal(command.placeholder, "Talk or type")
    assert.equal(command.value, "打开文件")
  })

  await t.test("a successful activation persists across reconnects until explicit mute", async t => {
    const { start, requests, connection, tracks, feed } = await mount(t)
    await start()
    assert.equal(localStorage.getItem(preference), "true")
    await connection("disconnected")
    assert.equal(tracks[0].stop.mock.callCount(), 1)
    await connection("connected")
    const socket = await start(true, false)
    assert.deepEqual(socket.sent, [{ type: "set_mode", hands_free: true, voice_out: false }, continuous])
    await feed(40, 0)
    assert.equal(socket.sent.at(-1).byteLength, 1280)
    await toggle()
    await connection("disconnected")
    await connection("connected")
    const next = await start(true, false)
    assert.equal(requests.length, 2)
    assert.deepEqual(next.sent, [{ type: "set_mode", hands_free: false, voice_out: false }])
  })

  await t.test("VNC disconnect releases pending permission, reconnect clears errors and opens a fresh silent socket", async t => {
    const { start, media, connection } = await mount(t)
    const delayed = Promise.withResolvers()
    const stop = t.mock.fn()
    media.getUserMedia = () => delayed.promise
    const old = await start()
    await old.receive({ type: "error", message: "old" })
    await connection("disconnected")
    assert.equal(old.sent.at(-1).reason, "disconnect")
    assert.equal(old.readyState, 3)
    await connection("connected")
    const socket = await start(true, false)
    await act(async () => delayed.resolve({ getTracks: () => [{ stop }] }))
    assert.equal(stop.mock.callCount(), 1)
    assert.equal(socket.readyState, 1)
    assert.equal(bar().textContent, "")
    phase("ready")
  })

  await t.test("continuous stream keeps accepting transcripts on shared ID; single mode deduplicates finished ID", async t => {
    const { start, feed } = await mount(t)
    const socket = await start()
    const streamId = "shared-stream"
    await feed(240, 0.14)
    await socket.receive({ type: "transcript", text: "开", utterance_id: streamId })
    assert.match(bar().textContent, /开/)
    await socket.receive({ type: "transcript", empty: true, final: true, utterance_id: streamId })
    assert.equal(bar().textContent, "")
    await socket.receive({ type: "transcript", text: "打开百度", utterance_id: streamId })
    assert.equal(bar().textContent, "打开百度")
    await socket.receive({ type: "transcript", text: "打开百度", final: true, utterance_id: streamId })
    await socket.receive({ type: "state", state: "thinking" })
    assert.match(bar().textContent, /打开百度/)
    await feed(40, 0.001)
    assert.equal(socket.sent.at(-1).byteLength, 1280)
    await socket.receive({ type: "transcript", text: "继续", utterance_id: streamId })
    assert.match(bar().textContent, /继续/)
    await socket.receive({ type: "transcript", text: "搜索天气", final: true, utterance_id: streamId })
    await socket.receive({ type: "state", state: "thinking" })
    assert.match(bar().textContent, /搜索天气/)
    assert.deepEqual(socket.sent.filter(e => e.type === "audio_start"), [continuous])

    // Single push-to-talk utterance still deduplicates late frames for a finished ID.
    await press(byName("Live Voice"))
    await key(window, " ", { repeat: false })
    const pttId = socket.sent.findLast(e => e.type === "audio_start" && e.mode === "single").utterance_id
    await key(window, " ", { type: "keyup" })
    await socket.receive({ type: "transcript", text: "单次", final: true, utterance_id: pttId })
    await socket.receive({ type: "transcript", text: "重复旧帧", utterance_id: pttId })
    assert.doesNotMatch(bar().textContent, /重复旧帧/)
  })

  await t.test("Reset waits for Live close before releasing the computer", async t => {
    const { start, reset } = await mount(t)
    const socket = await start()
    await key(byName("Computer actions"), "Enter")
    await press(find('[role="menuitem"]'))
    await press(action("Reset"))
    assert.equal(socket.sent.at(-1).reason, "reset")
    assert.equal(socket.readyState, 3)
    assert.equal(reset.mock.callCount(), 0)
    await act(async () => socket.onclose())
    assert.equal(reset.mock.callCount(), 1)
  })
})
