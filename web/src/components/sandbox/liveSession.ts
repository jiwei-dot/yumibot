import { socketURL } from "@/api/events"
import type { LiveClientEvent, LiveInterruptReason } from "@/api/liveTypes"
import { browserRecognition, cancelSpeech, createAudioPlayer, microphone, speak } from "@/lib/liveAudio"
import { audioInput, capabilities, command, handsFree, initial, interruptedView, liveEvent, playAudio,
  requiresLocalASR, working, type SessionEvent, type Snapshot } from "./liveEvents"

// Socket, keyboard and audio callbacks must see interrupts before React renders the next frame.
export function connect(render: (value: Snapshot) => void, disconnected: () => void) {
  const socket = new WebSocket(socketURL("/api/sandbox/live"))
  const resume = handsFree()
  let view = { ...initial, active: true, muted: !resume, micActivated: resume }
  let closed = false, suspended = false
  let fade: number | undefined, retry: number | undefined
  let epoch = 0, interrupted = -1
  let asr: boolean | undefined, voiceChoice: boolean | undefined
  let mic: ReturnType<typeof microphone> | undefined
  const input = audioInput(send)
  const pending: string[] = []
  const player = createAudioPlayer({ onPlaying: speaking => update({ speaking }) })

  function update(change: Partial<Snapshot>) {
    if (closed) return
    view = { ...view, ...change }
    render(view)
  }
  function send(event: LiveClientEvent | ArrayBuffer) {
    if (socket.readyState === 1) socket.send(event instanceof ArrayBuffer ? event : JSON.stringify(event))
  }
  const setMode = () => send({ type: "set_mode", hands_free: !view.muted, voice_out: view.voiceOut })
  const busy = () => working(view.state) || view.state === "speaking" || view.speaking
  function interrupt(reason: LiveInterruptReason) {
    if (closed) return
    // Even an idle desktop can have an outstanding MCP snapshot to invalidate.
    send({ type: "interrupt", reason })
    if (reason === "human_input" && !busy()) {
      if (view.annotations.length) update({ annotations: [] })
      return
    }
    pending.length = 0
    interrupted = epoch
    input.interrupt()
    window.clearTimeout(fade)
    player.flush()
    const speaking = !view.realtimeActive && view.speaking
    update(interruptedView(view, reason))
    if (speaking) {
      cancelSpeech()
      if (reason !== "disconnect" && reason !== "reset") listen()
    }
  }
  function sendUtterance(value: string, typed = true) {
    const text = value.trim()
    if (!text || closed) return
    if (typed && busy()) interrupt("barge_in")
    if (socket.readyState === 0) pending.push(text)
    else send({ type: "utterance", text })
    update(typed ? command(text) : liveEvent(view, { type: "transcript", final: true, text }))
  }
  function onError(error: string) {
    if (view.voiceprint.enrolling) toggleVoiceprint()
    handsFree(false)
    update({ muted: true, micActivated: false, pushing: false, error, level: 0, browserASR: false, listenState: "unavailable" })
    window.clearInterval(retry)
    mic?.stop()
    mic = undefined
    browser.setEnabled(false)
    setMode()
  }
  const suppress = () => !view.realtimeActive && view.voiceOut && (view.speaking || !!window.speechSynthesis?.speaking)
  function ready() {
    if (!view.muted) handsFree(true)
    update({ listenState: "listening", browserASR: asr === false })
  }
  const browser = browserRecognition({
    onReady: ready,
    onError(error) {
      if (view.muted || error !== "Speech recognition unavailable") return onError(error)
      // Keep hands-free enabled while waiting for local ASR without browser dictation.
      browser.setEnabled(false)
      update({ error, browserASR: false, listenState: "unavailable", level: 0 })
      if (asr) listen()
    },
    onSpeechStart() { if (!suppress()) update({ listenState: "speech" }) },
    onSpeechEnd() {
      update({ transcript: "", listenState: view.muted && !view.pushing ? "off" : "listening" })
      if (asr) listen()
    },
    onText(text, final) {
      if (suppress()) return
      if (final) sendUtterance(text, false)
      else update({ transcript: text, error: "" })
    },
  })
  function listen(commit = false) {
    if (closed) return
    const enabled = !suspended && (!view.muted || view.pushing)
    window.clearInterval(retry)
    const local = enabled && asr !== false && socket.readyState === 1
    if (local && !mic) {
      mic = microphone({
        onReady() { ready(); input.start(view.pushing) },
        onAudio: send,
        onStop: input.stop,
        onLevel: level => { if (level !== view.level) update({ level }) },
        onError,
      }, suppress)
    }
    mic?.setEnabled(local, commit)
    if (!enabled) update({ listenState: commit ? "decoding" : "off", browserASR: false, level: 0 })
    const offline = enabled && asr === false
    if (offline) {
      update({ transcript: "", browserASR: false, listenState: "unavailable", level: 0 })
      // Reassert the mode without opening a recording or changing the control epoch.
      retry = window.setInterval(() => { if (!busy() && !view.ask && !browser.speaking) setMode() }, 5000)
    }
    browser.setEnabled(offline && !requiresLocalASR(view) && !view.speaking, commit)
  }
  function push(value: boolean) {
    if (closed || suspended || !view.muted || value === view.pushing) return
    update({ pushing: value })
    listen(!value)
  }
  function suspend(value: boolean) {
    suspended = value
    if (value) update({ pushing: false })
    listen()
    if (value) interrupt("snip")
  }
  function toggleMute() {
    if (view.pushing) push(false)
    if (!view.muted && view.voiceprint.enrolling) toggleVoiceprint()
    update({ muted: !view.muted, micActivated: true, pushing: false, transcript: "", error: "" })
    if (view.muted) handsFree(false)
    listen()
    setMode()
  }
  function enrollVoiceprint() {
    update({ notice: null, error: "", voiceprint: { ...view.voiceprint, enrolling: true } })
    if (view.muted) toggleMute()
    else if (asr === false) listen()
    send({ type: "voiceprint_enroll" })
  }
  function toggleVoiceprint() {
    const { enrolled, enabled, enrolling } = view.voiceprint
    if (!enrolled && !enrolling) return enrollVoiceprint()
    send({ type: "voiceprint_toggle", enabled: !enrolling && !enabled })
    if (enrolling) update({ notice: null, voiceprint: { ...view.voiceprint, enrolling: false } })
  }
  function toggleVoiceOut() {
    voiceChoice = !view.voiceOut
    if (!voiceChoice && view.realtimeActive) player.flush(0)
    else if (!voiceChoice && view.speaking) {
      update({ speaking: false })
      cancelSpeech()
      listen()
    }
    update({ voiceOut: voiceChoice })
    setMode()
  }
  function confirm(approved: boolean) {
    const action_id = view.ask?.action_id
    if (!action_id) return
    send({ type: "confirm", action_id, approved })
    update({ ask: null, state: "idle", notice: null, error: "" })
  }
  function receive(event: SessionEvent) {
    if (event.type === "audio_clear") return player.clear(event.generation ?? 0)
    // ASR and voiceprint capabilities outlive the action that reported them.
    const stale = event.control_epoch && (event.control_epoch <= interrupted || event.control_epoch < epoch)
    if (!stale && !suspended && event.control_epoch && event.type !== "voiceprint") epoch = event.control_epoch
    if (event.type === "audio" || event.type === "audio_duck" || event.type === "audio_resume") {
      if (!suspended && !stale) playAudio(view, event, player)
      return
    }
    const change = stale && event.type !== "voiceprint" ? {} : capabilities(view, event, voiceChoice)
    const wasLocal = requiresLocalASR(view)
    if (change.realtimeActive !== undefined) {
      if (view.realtimeActive) player.flush(0)
      else if (view.speaking) cancelSpeech()
    }
    if (change.voiceprint || change.realtimeActive !== undefined) update(change)
    const available = event.asr_available ?? asr ?? (event.type === "state" ? true : undefined)
    const changed = available !== asr
    asr = available
    if (changed && asr && view.error === "Speech recognition unavailable") update({ error: "" })
    // A lock must abort even an unfinished browser phrase.
    if ((asr !== undefined && wasLocal !== requiresLocalASR(view)) || (changed && !browser.speaking)) listen()
    if (change.realtimeActive !== undefined) setMode()
    if (suspended || stale || event.type === "voiceprint") return
    if (event.type === "transcript" && (asr === false || browser.speaking || !input.accepts(view, event))) return
    if (asr === false || (changed && !view.muted)) event = { ...event, listen_state: undefined }
    update(liveEvent(view, event))
    if (event.type === "hud") {
      window.clearTimeout(fade)
      if (view.hud) fade = window.setTimeout(() => update({ hud: null }), 1800)
    }
    if (event.type === "say" && event.text && view.voiceOut && !view.realtimeActive) {
      // Suppress echo without closing the continuous PCM stream.
      listen()
      const ended = () => {
        if (closed || view.realtimeActive || !view.speaking || window.speechSynthesis?.pending) return
        update({ speaking: false })
        listen()
      }
      if (!speak(event.text, ended)) { ended(); update({ error: "Voice output unavailable" }) }
    }
  }
  function close(reason: "disconnect" | "reset") {
    if (closed) return
    interrupt(reason)
    player.close()
    closed = true
    window.clearInterval(retry)
    socket.onopen = socket.onmessage = socket.onerror = socket.onclose = null
    mic?.stop()
    browser.setEnabled(false)
    const released = reason === "reset" && socket.readyState !== 3
      ? new Promise<void>(resolve => { socket.onclose = () => resolve() }) : undefined
    socket.close()
    return released
  }
  socket.onopen = () => {
    setMode()
    // Restored sessions wait for the initial ASR capability. Honor a click made while connecting.
    if (!view.muted && !resume) listen()
    for (const text of pending.splice(0)) send({ type: "utterance", text })
    update({ error: "" })
  }
  socket.onmessage = ({ data }) => {
    let event: SessionEvent
    try { event = JSON.parse(data) } catch { return }
    if (event?.type) receive(event)
  }
  socket.onerror = socket.onclose = () => {
    const error = view.error || "Live disconnected"
    close("disconnect")
    render({ ...initial, error })
    disconnected()
  }
  render(view)
  return { close, interrupt, toggleMute, toggleVoiceOut, sendUtterance, push, busy, confirm, suspend,
    dismiss: (layer: "annotations" | "reply") => update(layer === "reply" ? { reply: null } : { annotations: [] }),
    enrollVoiceprint, toggleVoiceprint, clearVoiceprint: () => send({ type: "voiceprint_clear" }) }
}
