import type { LiveAnnotation, LiveClientEvent, LiveInterruptReason, LiveListenState, LiveServerEvent, LiveState } from "@/api/liveTypes"
import type { createAudioPlayer } from "@/lib/liveAudio"

type VolumeEvent = { type: "audio_duck" } | { type: "audio_resume" }
export type SessionEvent = LiveServerEvent | (VolumeEvent & { control_epoch?: number })

const preference = "yumibot.live.handsFree"
export function handsFree(value?: boolean) {
  try {
    if (value !== undefined) localStorage.setItem(preference, String(value))
    return localStorage.getItem(preference) === "true"
  } catch { return false }
}

type Delivery = "reply" | "canvas" | "blocked" | "complete" | null

export const initial = {
  active: false, state: "idle" as LiveState, transcript: "", goal: "", spoken: "", speaking: false,
  hud: null as LiveServerEvent | null, notice: null as LiveServerEvent | null, ask: null as LiveServerEvent | null,
  listenState: "off" as LiveListenState, browserASR: false, voiceOut: false, realtimeActive: false,
  voiceprint: { available: false, enrolled: false, enabled: false, enrolling: false },
  muted: true, micActivated: false, pushing: false, level: 0, error: "", completion: 0,
  annotations: [] as LiveAnnotation[], reply: null as LiveServerEvent | null, delivery: null as Delivery,
}
export type Snapshot = typeof initial
export const working = (state: LiveState) => state === "thinking" || state === "acting"
export const requiresLocalASR = (view: Snapshot) => view.realtimeActive || view.voiceprint.enabled || view.voiceprint.enrolling

export function playAudio(view: Snapshot, event: SessionEvent, player: ReturnType<typeof createAudioPlayer>) {
  if (!view.realtimeActive || !view.voiceOut) return
  if (event.type === "audio_duck" || event.type === "audio_resume") return player.setDucked(event.type === "audio_duck")
  if (event.audio_pcm16_b64) player.enqueue(event.audio_pcm16_b64, event.sample_rate, event.generation)
  if (event.done) player.finish(event.generation)
}

// Continuous streams can reuse an ID. Push-to-talk accepts only the current utterance's final.
export function audioInput(send: (event: LiveClientEvent) => void) {
  let single = "", lastFinal = ""
  return {
    start(pushing: boolean) {
      single = pushing ? crypto.randomUUID() : ""
      send(single ? { type: "audio_start", mode: "single", utterance_id: single, sample_rate: 16000 }
        : { type: "audio_start", mode: "continuous", sample_rate: 16000 })
    },
    stop(commit: boolean) {
      if (commit && single) send({ type: "audio_commit", utterance_id: single })
      else { single = ""; send({ type: "audio_stop" }) }
    },
    interrupt() { single = "" },
    accepts(view: Snapshot, event: LiveServerEvent) {
      const id = event.utterance_id
      if (id && view.muted && !view.pushing && !single) return false
      if (id && (id === lastFinal || (single && id !== single))) return false
      if (single && (event.empty || event.final)) {
        lastFinal = id ?? ""
        single = ""
      }
      return true
    },
  }
}

export function command(goal: string): Partial<Snapshot> {
  return { goal, error: "", notice: null, transcript: "", spoken: "", ask: null, state: "idle",
    annotations: [], reply: null, hud: null, delivery: null }
}

export function interruptedView(view: Snapshot, reason: LiveInterruptReason): Partial<Snapshot> {
  const clear = reason === "esc" || reason === "disconnect" || reason === "reset"
  return { state: "idle", hud: null, notice: null, ask: null, goal: "", spoken: "", speaking: false, transcript: "",
    delivery: null, reply: clear ? null : view.reply,
    annotations: clear || reason === "snip" || reason === "human_input" ? [] : view.annotations }
}

// Apply session capabilities together before choosing a microphone or browser recognizer.
export function capabilities(view: Snapshot, event: LiveServerEvent, voiceChoice?: boolean): Partial<Snapshot> {
  if (event.type === "voiceprint") {
    return { voiceprint: {
      available: event.voiceprint_available ?? view.voiceprint.available,
      enrolled: event.voiceprint_enrolled ?? view.voiceprint.enrolled,
      enabled: event.voiceprint_enabled ?? view.voiceprint.enabled,
      enrolling: event.voiceprint_enrolling ?? view.voiceprint.enrolling,
    } }
  }
  if (event.realtime_active !== undefined && event.realtime_active !== view.realtimeActive) {
    return { realtimeActive: event.realtime_active, voiceOut: voiceChoice ?? event.realtime_active, speaking: false }
  }
  return {}
}

// A delivery is provisional until idle. Never infer a new success from a still-visible overlay.
export function liveEvent(view: Snapshot, event: LiveServerEvent): Partial<Snapshot> {
  const { state, text = "", listen_state } = event
  switch (event.type) {
    case "state": {
      const listening: Partial<Snapshot> = listen_state && !view.browserASR ? { listenState: listen_state } : {}
      if (!state) return listening
      if (state === "idle" && (view.delivery === "canvas" || view.delivery === "reply") && !view.error) {
        return { ...listening, state, ask: null, delivery: "complete", completion: view.completion + 1 }
      }
      if (working(state) && !working(view.state)) {
        return { ...listening, state, ask: null, error: "", delivery: null, notice: view.notice?.done ? null : view.notice }
      }
      return { ...listening, state, ask: state === "waiting" ? view.ask : null }
    }
    case "transcript": {
      const ready = view.muted && !view.pushing ? "off" : "listening"
      if (event.empty || event.final) {
        // A final can still be background speech. Even thinking precedes the
        // model's decision, so leave overlay replacement to the server.
        const result = !event.empty && text.trim() ? { goal: text.trim(), error: "" } : {}
        return { ...result, transcript: "", listenState: listen_state ?? ready }
      }
      return { transcript: text, listenState: listen_state ?? "speech", error: "" }
    }
    case "notice":
      return { notice: event, error: "", goal: event.goal || view.goal, delivery: event.done === true ? "complete" : null,
        ...(event.done === true ? { state: "idle", ask: null, completion: view.completion + 1 } : {}) }
    case "canvas": {
      const annotations = event.mode === "clear" ? [] : event.items?.slice(0, 8) ?? []
      if (!annotations.length) return { annotations, delivery: view.delivery === "canvas" ? null : view.delivery }
      if (view.delivery === "blocked" || view.delivery === "complete" || view.delivery === "reply") return { annotations }
      return { annotations, delivery: event.done === false || view.error ? null : "canvas", notice: null }
    }
    case "reply":
      if (event.mode === "clear") return { reply: null, delivery: view.delivery === "reply" ? null : view.delivery }
      if (!text.trim() && !event.title?.trim()) return {}
      if (event.status === "blocked" || event.done === false || view.error) return { reply: event, delivery: "blocked" }
      if (view.delivery === "complete") return { reply: event }
      return { reply: event, delivery: "reply", notice: null }
    case "ask":
      return { ask: event, state: "waiting", delivery: null, error: "" }
    case "error":
      return { error: event.message || "Live unavailable", state: "idle", ask: null, notice: null, transcript: "", delivery: null }
    case "hud":
      return { hud: event.kind === "clear" ? null : event }
    case "say":
      return text ? { spoken: text, transcript: "", error: "", speaking: view.realtimeActive ? view.speaking : view.voiceOut } : {}
    default:
      return {}
  }
}
