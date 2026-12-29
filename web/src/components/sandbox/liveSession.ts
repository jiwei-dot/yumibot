import { socketURL } from "@/api/events"
import type { LiveClientEvent, LiveInterruptReason, LiveServerEvent } from "@/api/liveTypes"
import { browserRecognition, cancelSpeech, microphone, speak } from "@/lib/liveAudio"
import { command, initial, interruptedView, liveEvent, working, type Snapshot } from "./liveEvents"

// Socket, keyboard and audio callbacks must see interrupts before React renders the next frame.
export function connect(render: (value: Snapshot) => void, disconnected: () => void) {
  const socket = new WebSocket(socketURL("/api/sandbox/live"))
  let view = { ...initial, active: true }
  let closed = false, suspended = false
  let fade: number | undefined
  let epoch = 0, interrupted = -1, retryAfter = 0
  let asr: boolean | undefined
  let mic: ReturnType<typeof microphone> | undefined
  let utterance = ""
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
    utterance = ""
    window.clearTimeout(fade)
    const speaking = view.speaking
    update(interruptedView(view, reason))
    if (speaking) cancelSpeech()
    if (reason !== "barge_in" && reason !== "disconnect" && reason !== "reset") {
      mic?.setEnabled(false)
      listen()
    }
  }
  function sendUtterance(value: string) {
    const text = value.trim()
    if (!text || closed) return
    const resume = view.speaking
    if (busy()) interrupt("barge_in")
    if (resume || utterance) {
      utterance = ""
      mic?.setEnabled(false)
      listen()
    }
    if (socket.readyState === 0) pending.push(text)
    else send({ type: "utterance", text })
    update(command(text))
  }
  const startAudio = (utterance_id: string) => send({ type: "audio_start", utterance_id, sample_rate: 16000 })
  function probe() {
    if (asr !== false || busy() || view.ask || suspended) return
    retryAfter = Date.now() + 5000
    // Close the empty recording immediately. Its ID never owns the PCM stream.
    const utterance_id = crypto.randomUUID()
    startAudio(utterance_id)
    send({ type: "audio_commit", utterance_id })
  }
  function onSpeechStart() {
    if (busy()) interrupt("barge_in")
    if (asr === false && Date.now() >= retryAfter) probe()
    update({ state: "listening", error: "", transcript: "", notice: null, spoken: "" })
  }
  function onError(error: string) {
    update({ muted: true, micActivated: false, pushing: false, error, level: 0 })
    mic?.stop()
    mic = undefined
    browser.setEnabled(false)
    setMode()
  }
  const suppress = () => view.voiceOut && !!window.speechSynthesis?.speaking
  const browser = browserRecognition({
    onSpeechStart: () => { if (!suppress()) onSpeechStart() },
    onSpeechEnd() {
      if (view.transcript) update({ transcript: "" })
      if (asr) listen()
    },
    onError,
    onText(text, final) {
      if (suppress()) return
      if (final) sendUtterance(text)
      else update({ transcript: text, error: "" })
    },
  })
  function listen(commit = false) {
    if (closed) return
    const enabled = !suspended && !view.speaking && (!view.muted || view.pushing) && asr !== undefined
    if (enabled && asr && !mic) {
      mic = microphone({
        onSpeechStart() {
          onSpeechStart()
          utterance = crypto.randomUUID()
          startAudio(utterance)
        },
        onAudio: data => { if (utterance) send(data) },
        onSpeechEnd: () => { if (utterance) send({ type: "audio_commit", utterance_id: utterance }) },
        onLevel: level => { if (level !== view.level) update({ level }) },
        onError,
      }, suppress)
    }
    browser.setEnabled(enabled && !asr, commit)
    mic?.setEnabled(enabled && !!asr, commit)
  }
  function push(value: boolean) {
    if (closed || suspended || !view.muted || value === view.pushing) return
    update({ pushing: value })
    if (value) probe()
    listen(!value)
  }
  function suspend(value: boolean) {
    suspended = value
    if (value) {
      update({ pushing: false })
      interrupt("snip")
    } else listen()
  }
  function toggleMute() {
    update({ muted: !view.muted, micActivated: true, pushing: false, transcript: "", error: "" })
    if (!view.muted) probe()
    listen()
    setMode()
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
    if (event.asr_available !== undefined && event.asr_available !== asr) {
      asr = event.asr_available
      if (!asr) {
        if (utterance) update({ transcript: "" })
        utterance = ""
        retryAfter = Date.now() + 5000
      }
      // Let browser speech finish once before switching back to local PCM.
      if (!browser.speaking) listen()
    }
    if (suspended) return
    // Ignore delayed frames from an interrupted action, even if the next turn hasn't started.
    if (event.control_epoch) {
      if (event.control_epoch <= interrupted || event.control_epoch < epoch) return
      epoch = event.control_epoch
    }
    if (event.type === "transcript") {
      if (event.utterance_id && event.utterance_id !== utterance) return
      if (event.empty || event.final) utterance = ""
    }
    update(liveEvent(view, event))
    if (event.type === "hud") {
      window.clearTimeout(fade)
      if (view.hud) fade = window.setTimeout(() => update({ hud: null }), 1800)
    }
    if (event.type === "say" && event.text && view.voiceOut) {
      // Gate both capture paths, including the pre-roll, for the entire synthesis queue.
      listen()
      const ended = () => {
        if (closed || !view.speaking || window.speechSynthesis?.pending) return
        update({ speaking: false })
        listen()
      }
      if (!speak(event.text, ended)) { ended(); update({ error: "Voice output unavailable" }) }
    }
  }
  function dismiss(layer: "annotations" | "reply") {
    update(layer === "reply" ? { reply: null } : { annotations: [] })
  }
  function close(reason: "disconnect" | "reset") {
    if (closed) return
    interrupt(reason)
    closed = true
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
  return { close, dismiss, interrupt, toggleMute, toggleVoiceOut, sendUtterance, push, busy, confirm, suspend }
}
