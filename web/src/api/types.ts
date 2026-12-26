export interface User {
  id: string
  email: string
  username: string
  role: string
  quota?: Quota
}

export interface Policy {
  allow_model_selection: boolean
  show_execution_details: boolean
  allow_multi_agent: boolean
}

export interface Bootstrap {
  user: User
  policy: Policy
  allowed_models: string[]
  sandbox: Sandbox
}

export interface Sandbox {
  id: string
  state: "running" | "paused" | "stopped"
}

export interface Directory {
  path: string
  entries: { name: string; is_dir: boolean; size_bytes: number }[]
}

export interface Thread {
  id: string
  title: string
}

export interface Attachment {
  attachment_id: string
  name: string
  size_bytes: number
}

export type Status = "pending" | "running" | "succeeded" | "failed" | "canceled"

export interface ProjectedEvent {
  turn_id: string
  sequence: number
  kind: "progress" | "detail" | "status" | "answer" | "file" | "error"
  status?: Status
  text?: string
  file?: Attachment
}

export interface ProjectedResponse {
  turn_id: string
  status: Status
  model?: string
  engine?: string
  events?: ProjectedEvent[]
  error?: { code: string; message: string }
}

export interface Turn extends ProjectedResponse {
  prompt?: string
}

export interface TurnInput {
  prompt: string
  model?: string
  attachment_ids?: string[]
}

export interface Quota {
  daily_api_micros: number
  root_turn_api_micros: number
  requests_per_minute: number
}

export interface Pool {
  id: string
  name: string
}

export interface Account {
  id: string
  pool_id: string
  engine_family: string
  auth_kind: "oauth_subscription" | "api_key"
  priority: number
  base_url: string
  status: string
  metadata: {
    reserve_micros?: number
    input_micros_per_million?: number
    output_micros_per_million?: number
  }
}

export interface Usage {
  cost_micros: number
  input_tokens: number
  output_tokens: number
  attempts: (Omit<Usage, "attempts"> & { id: string; engine: string; status: string })[]
}
