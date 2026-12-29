export type LiveState = "idle" | "listening" | "thinking" | "acting" | "speaking" | "paused"

export type LiveInterruptReason = "barge_in" | "esc" | "take_control" | "stop"

export type LiveHudKind = "cursor" | "click" | "double_click" | "right_click" | "scroll" | "highlight" | "clear"

export type LiveClientEvent =
  | { type: "audio_start"; sample_rate?: number }
  | { type: "audio_commit" }
  | { type: "utterance"; text: string }
  | { type: "interrupt"; reason: LiveInterruptReason }
  | { type: "set_mode"; hands_free?: boolean; voice_out?: boolean }

export interface LiveServerEvent {
  type: "state" | "transcript" | "hud" | "say" | "error"
  state?: LiveState
  control_epoch?: number
  asr_available?: boolean
  vision_engine?: string
  text?: string
  final?: boolean
  kind?: LiveHudKind
  x?: number
  y?: number
  box?: [number, number, number, number]
  label?: string
  code?: string
  message?: string
}
