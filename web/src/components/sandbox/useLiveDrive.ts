import { useCallback, useEffect, useRef, useState } from "react"
import { socketURL } from "@/api/events"
import type { LiveClientEvent, LiveInterruptReason, LiveServerEvent, LiveState } from "@/api/liveTypes"
import { browserRecognition, cancelSpeech, microphone, speak } from "@/lib/liveAudio"

const initial = {
  active: false, state: "idle" as LiveState, transcript: "", finalTranscript: "", spoken: "",
  hud: null as LiveServerEvent | null, voiceOut: true, muted: false, pushing: false, level: 0,
  asrAvailable: undefined as boolean | undefined, visionEngine: "", error: "",
}
type Snapshot = typeof initial

// Keep the current state synchronous across socket, keyboard and audio callbacks.
function connect(render: (value: Snapshot) => void) {
  const socket = new WebSocket(socketURL("/api/sandbox/live"))
  let view = { ...initial, active: true }
  let closed = false
  let fade: number | undefined
  let micError = ""
  let epoch = 0, interrupted = -1

  function update(change: Partial<Snapshot>) {
    if (closed) return
    view = { ...view, ...change }
    render(view)
  }
  function send(event: LiveClientEvent | ArrayBuffer) {
    if (socket.readyState === 1) socket.send(event instanceof ArrayBuffer ? event : JSON.stringify(event))
  }
  function setMode() {
    send({ type: "set_mode", hands_free: !view.muted, voice_out: view.voiceOut })
  }
  function interrupt(reason: LiveInterruptReason) {
    cancelSpeech()
    send({ type: "interrupt", reason })
    window.clearTimeout(fade)
    interrupted = epoch
    update({ state: "idle", hud: null, spoken: "", transcript: "" })
    // Discard pending recognition results from the old command, but keep a new barge-in.
    if (reason === "esc" || reason === "take_control") {
      mic.setEnabled(false)
      listen()
    }
  }
  function busy() {
    return view.state === "acting" || view.state === "thinking" || view.state === "speaking" ||
      window.speechSynthesis?.speaking || window.speechSynthesis?.pending
  }
  function onSpeechStart() {
    if (busy()) interrupt("barge_in")
  }
  function sendUtterance(text: string) {
    if (!text.trim()) return
    send({ type: "utterance", text: text.trim() })
    update({ finalTranscript: text.trim(), transcript: "", spoken: "" })
  }
  const recognize = browserRecognition({
    onSpeechStart,
    onError(error) {
      mic.setEnabled(false)
      update({ error })
    },
    onText: (text, final) => final ? sendUtterance(text) : update({ transcript: text, spoken: "" }),
  })
  const mic = microphone({
    onSpeechStart() {
      onSpeechStart()
      if (view.asrAvailable) send({ type: "audio_start", sample_rate: 16000 })
    },
    onAudio: data => { if (view.asrAvailable) send(data) },
    onSpeechEnd: () => { if (view.asrAvailable) send({ type: "audio_commit" }) },
    onLevel: level => { if (level !== view.level) update({ level }) },
    onError(error) {
      micError = error
      if (view.asrAvailable || error === "Microphone access denied") update({ error })
    },
  })
  mic.setEnabled(false)
  function listen(commit = false) {
    const enabled = (!view.muted || view.pushing) && view.asrAvailable !== undefined
    mic.setEnabled(enabled, commit)
    recognize(enabled && !view.asrAvailable, commit)
  }
  function push(value: boolean) {
    if (closed || !view.muted || value === view.pushing) return
    update({ pushing: value })
    listen(!value)
  }
  function toggleMute() {
    update({ muted: !view.muted, pushing: false, transcript: "", error: view.asrAvailable ? micError : "" })
    listen()
    setMode()
  }
  function toggleVoiceOut() {
    if (view.voiceOut) cancelSpeech()
    update({ voiceOut: !view.voiceOut })
    setMode()
  }
  function receive(event: LiveServerEvent) {
    if (event.vision_engine) update({ visionEngine: event.vision_engine })
    if (event.asr_available !== undefined && event.asr_available !== view.asrAvailable) {
      mic.setEnabled(false)
      update({ asrAvailable: event.asr_available, error: event.asr_available ? micError : "" })
      listen()
    }
    // Frames already in flight when we interrupted must not revive speech or the HUD.
    if (event.control_epoch) {
      if (event.control_epoch <= interrupted || event.control_epoch < epoch) return
      epoch = event.control_epoch
    }
    switch (event.type) {
      case "state":
        if (event.state) update({ state: event.state })
        break
      case "transcript":
        update(event.final ? { finalTranscript: event.text ?? "", transcript: "", spoken: "" } :
          { transcript: event.text ?? "", spoken: "" })
        break
      case "hud":
        window.clearTimeout(fade)
        if (event.kind === "clear") update({ hud: null })
        else {
          update({ hud: event })
          fade = window.setTimeout(() => update({ hud: null }), 1800)
        }
        break
      case "say":
        if (event.text) {
          update({ spoken: event.text, transcript: "" })
          if (view.voiceOut && !speak(event.text)) update({ error: "Voice output unavailable" })
        }
        break
      case "error":
        update({ error: event.message || "Live voice unavailable" })
    }
  }
  function stop(error = "") {
    if (closed) return
    interrupt("stop")
    closed = true
    socket.onopen = socket.onmessage = socket.onerror = socket.onclose = null
    socket.close()
    mic.stop()
    recognize(false)
    render({ ...initial, error })
  }
  socket.onopen = setMode
  socket.onmessage = ({ data }) => {
    let event: LiveServerEvent
    try { event = JSON.parse(data) } catch { return }
    if (event?.type) receive(event)
  }
  socket.onerror = socket.onclose = () => stop("Live voice disconnected")
  render(view)
  return { stop, interrupt, toggleMute, toggleVoiceOut, sendUtterance, push, busy, get closed() { return closed } }
}

export function useLiveDrive() {
  const [view, setView] = useState(initial)
  const session = useRef<ReturnType<typeof connect> | null>(null)
  function start() {
    if (session.current && !session.current.closed) return
    try {
      session.current = connect(setView)
    } catch {
      setView({ ...initial, error: "Live voice unavailable" })
    }
  }
  function stop() {
    session.current?.stop()
    session.current = null
    setView(initial)
  }
  useEffect(() => () => { session.current?.stop() }, [])
  useEffect(() => {
    if (!view.active || !view.muted) return
    const current = session.current!
    const space = (e: KeyboardEvent) => e.code === "Space" || e.key === " "
    function down(e: KeyboardEvent) {
      if (!space(e) || e.altKey || e.ctrlKey || e.metaKey || e.isComposing ||
        (e.target instanceof Element && e.target.closest("button,input,textarea,[contenteditable=true]"))) return
      e.preventDefault()
      e.stopPropagation()
      if (!e.repeat) current.push(true)
    }
    const release = () => current.push(false)
    function up(e: KeyboardEvent) { if (space(e)) release() }
    window.addEventListener("keydown", down, true)
    window.addEventListener("keyup", up, true)
    window.addEventListener("blur", release)
    return () => {
      window.removeEventListener("keydown", down, true)
      window.removeEventListener("keyup", up, true)
      window.removeEventListener("blur", release)
    }
  }, [view.active, view.muted])
  const interrupt = useCallback((reason: LiveInterruptReason) => {
    const live = session.current
    if (live && !live.closed) live.interrupt(reason)
  }, [])
  return {
    ...view, start, stop, interrupt,
    toggleMute: () => session.current?.toggleMute(),
    toggleVoiceOut: () => session.current?.toggleVoiceOut(),
    sendUtterance: (text: string) => session.current?.sendUtterance(text),
    escape() {
      const live = session.current
      if (!live || live.closed || !live.busy()) return false
      live.interrupt("esc")
      return true
    },
  }
}
