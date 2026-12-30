export type LiveState = "idle" | "listening" | "thinking" | "acting" | "speaking" | "waiting" | "paused"

export type LiveListenState = "off" | "listening" | "speech" | "decoding" | "unavailable"

export type LiveAskKind = "confirm" | "clarify"

export type LiveInterruptReason =
  | "barge_in"
  | "esc"
  | "take_control"
  | "human_input"
  | "stop"
  | "disconnect"
  | "snip"
  | "reset"

export type LiveHudKind =
  | "cursor"
  | "click"
  | "double_click"
  | "right_click"
  | "drag"
  | "scroll"
  | "highlight"
  | "clear"

export type LiveClientEvent =
  | { type: "audio_start"; utterance_id?: string; mode?: "continuous" | "single"; sample_rate?: number }
  | { type: "audio_commit"; utterance_id?: string }
  | { type: "audio_stop" }
  | { type: "utterance"; text: string }
  | { type: "interrupt"; reason: LiveInterruptReason }
  | { type: "set_mode"; hands_free?: boolean; voice_out?: boolean }
  | { type: "confirm"; action_id: string; approved: boolean }
  | { type: "voiceprint_enroll" }
  | { type: "voiceprint_toggle"; enabled: boolean }
  | { type: "voiceprint_clear" }

export type LiveAnnotationKind = "box" | "circle" | "arrow" | "line" | "callout"

export type LiveAnnotationColor = "blue" | "orange" | "green" | "red"

export interface LiveAnnotation {
  id: string
  kind: LiveAnnotationKind
  color?: LiveAnnotationColor
  box?: [number, number, number, number]
  from?: [number, number]
  to?: [number, number]
  anchor?: [number, number] | [number, number, number, number]
  text?: string
}

export interface LiveServerEvent {
  type: "state" | "transcript" | "hud" | "canvas" | "reply" | "notice" | "ask" | "say" | "voiceprint" | "error"
    | "audio" | "audio_clear"
  realtime_active?: boolean
  audio_pcm16_b64?: string
  sample_rate?: number
  generation?: number
  state?: LiveState
  listen_state?: LiveListenState
  control_epoch?: number
  asr_available?: boolean
  voiceprint_available?: boolean
  voiceprint_enrolled?: boolean
  voiceprint_enabled?: boolean
  voiceprint_enrolling?: boolean
  vision_engine?: string
  utterance_id?: string
  text?: string
  final?: boolean
  empty?: boolean
  step?: number
  max_steps?: number
  done?: boolean
  goal?: string
  action_id?: string
  ask_kind?: LiveAskKind
  revision?: number
  mode?: "replace" | "clear"
  items?: LiveAnnotation[]
  spotlight?: boolean
  reply_id?: string
  title?: string
  status?: "answer" | "summary" | "blocked"
  anchor?: [number, number] | [number, number, number, number]
  kind?: LiveHudKind
  has_coords?: boolean
  x?: number
  y?: number
  to_x?: number
  to_y?: number
  box?: [number, number, number, number]
  label?: string
  code?: string
  message?: string
}
