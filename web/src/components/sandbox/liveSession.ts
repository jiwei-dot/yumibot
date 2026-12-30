import { socketURL } from "@/api/events"
import type { LiveClientEvent, LiveInterruptReason, LiveServerEvent } from "@/api/liveTypes"
import { browserRecognition, cancelSpeech, microphone, speak } from "@/lib/liveAudio"
import { command, initial, interruptedView, liveEvent, working, type Snapshot } from "./liveEvents"

const preference = "yumibot.live.handsFree"
function handsFree(value?: boolean) {
  try {
    if (value !== undefined) localStorage.setItem(preference, String(value))
    return localStorage.getItem(preference) === "true"
  } catch { return false }
}

// Socket, keyboard and audio callbacks must see interrupts before React renders the next frame.
export function connect(render: (value: Snapshot) => void, disconnected: () => void) {
  const socket = new WebSocket(socketURL("/api/sandbox/live"))
  const resume = handsFree()
  let view = { ...initial, active: true, muted: !resume, micActivated: resume }
  let closed = false, suspended = false
  let fade: number | undefined, retry: number | undefined
  let epoch = 0, interrupted = -1
  let asr: boolean | undefined
  let mic: ReturnType<typeof microphone> | undefined
  let single = "", lastFinal = ""
  const pending: string[] = []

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
    if (reason === "human_input" && !busy()) {
      if (view.annotations.length) update({ annotations: [] })
      return
    }
    send({ type: "interrupt", reason })
    pending.length = 0
    interrupted = epoch
    single = ""
    window.clearTimeout(fade)
    const speaking = view.speaking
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
  const suppress = () => view.voiceOut && (view.speaking || !!window.speechSynthesis?.speaking)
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
        onReady() {
          ready()
          single = view.pushing ? crypto.randomUUID() : ""
          send(single ? { type: "audio_start", mode: "single", utterance_id: single, sample_rate: 16000 }
            : { type: "audio_start", mode: "continuous", sample_rate: 16000 })
        },
        onAudio: send,
        onStop(commit) {
          if (commit && single) send({ type: "audio_commit", utterance_id: single })
          else { single = ""; send({ type: "audio_stop" }) }
        },
        onLevel: level => { if (level !== view.level) update({ level }) },
        onError,
      }, suppress)
    }
    mic?.setEnabled(local, commit)
    if (!enabled) update({ listenState: commit ? "decoding" : "off", browserASR: false, level: 0 })
    if (enabled && asr === false && !view.speaking) {
      // Reassert the mode without opening a recording or changing the control epoch.
      retry = window.setInterval(() => { if (!busy() && !view.ask && !browser.speaking) setMode() }, 5000)
    }
    browser.setEnabled(enabled && asr === false && !view.speaking, commit)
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
    if (view.muted) toggleMute()
    send({ type: "voiceprint_enroll" })
    update({ notice: null, error: "", voiceprint: { ...view.voiceprint, enrolling: true } })
  }
  function toggleVoiceprint() {
    const { enrolled, enabled, enrolling } = view.voiceprint
    if (!enrolled && !enrolling) return enrollVoiceprint()
    send({ type: "voiceprint_toggle", enabled: !enrolling && !enabled })
    if (enrolling) update({ notice: null, voiceprint: { ...view.voiceprint, enrolling: false } })
  }
  function toggleVoiceOut() {
    if (view.voiceOut && view.speaking) {
      update({ speaking: false })
      cancelSpeech()
      listen()
    }
    update({ voiceOut: !view.voiceOut })
    setMode()
  }
  function confirm(approved: boolean) {
    const action_id = view.ask?.action_id
    if (!action_id) return
    send({ type: "confirm", action_id, approved })
    update({ ask: null, state: "idle", notice: null, error: "" })
  }
  function receive(event: LiveServerEvent) {
    if (event.type === "voiceprint") return update(liveEvent(view, event))
    const available = event.asr_available ?? (asr === undefined && event.type === "state" ? true : undefined)
    if (available !== undefined && available !== asr) {
      asr = available
      if (!asr) update({ transcript: "", listenState: "unavailable" })
      else if (view.error === "Speech recognition unavailable") update({ error: "" })
      // Finish the current browser phrase before handing the microphone back to local ASR.
      if (!browser.speaking) listen()
      if (asr && !view.muted) event = { ...event, listen_state: undefined }
    }
    if (suspended) return
    // Ignore delayed frames from an interrupted action, even if the next turn hasn't started.
    if (event.control_epoch) {
      if (event.control_epoch <= interrupted || event.control_epoch < epoch) return
      epoch = event.control_epoch
    }
    if (event.type === "transcript") {
      const id = event.utterance_id
      if (asr === false || browser.speaking || (view.muted && !view.pushing && !single && id)) return
      if (id && (id === lastFinal || (single && id !== single))) return
      if (single && (event.empty || event.final)) {
        lastFinal = id ?? ""
        single = ""
      }
    }
    update(liveEvent(view, event))
    if (event.type === "hud") {
      window.clearTimeout(fade)
      if (view.hud) fade = window.setTimeout(() => update({ hud: null }), 1800)
    }
    if (event.type === "say" && event.text && view.voiceOut) {
      // Suppress echo without closing the continuous PCM stream.
      listen()
      const ended = () => {
        if (closed || !view.speaking || window.speechSynthesis?.pending) return
        update({ speaking: false })
        listen()
      }
      if (!speak(event.text, ended)) { ended(); update({ error: "Voice output unavailable" }) }
    }
  }
  function close(reason: "disconnect" | "reset") {
    if (closed) return
    interrupt(reason)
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
    let event: LiveServerEvent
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
