export type LiveState = "idle" | "listening" | "thinking" | "acting" | "speaking" | "waiting" | "paused"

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
  | { type: "audio_start"; utterance_id?: string; sample_rate?: number }
  | { type: "audio_commit"; utterance_id?: string }
  | { type: "utterance"; text: string }
  | { type: "interrupt"; reason: LiveInterruptReason }
  | { type: "set_mode"; hands_free?: boolean; voice_out?: boolean }
  | { type: "confirm"; action_id: string; approved: boolean }

export interface LiveServerEvent {
  type: "state" | "transcript" | "hud" | "notice" | "ask" | "say" | "error"
  state?: LiveState
  control_epoch?: number
  asr_available?: boolean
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
