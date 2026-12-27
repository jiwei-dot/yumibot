export interface AuthStatus {
  initialized: boolean
}

export interface Invite {
  id: string
  code_prefix: string
  label: string
  max_uses: number
  used_count: number
  created_at: string
  expires_at?: string
  revoked_at?: string
  active: boolean
}

export interface CreateInvite {
  label?: string
  max_uses?: number
  expires_hours?: number
}

export interface CreatedInvite {
  invite: Invite
  code: string
}

export interface User {
  id: string
  email: string
  username: string
  role: string
  quota?: Quota
  has_quota_override?: boolean
}

export interface Policy {
  allow_model_selection: boolean
  show_execution_details: boolean
  allow_multi_agent: boolean
}

export interface Bootstrap {
  user: User
  policy: Policy
  model_catalog?: ProviderCatalog[]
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

export interface ProjectedWork {
  id?: string
  kind: "reasoning" | "command" | "file" | "tool" | "delegation" | "commentary"
  phase?: "running" | "succeeded" | "failed" | "canceled"
  name?: string
  target?: string
}

export interface ProjectedEvent {
  time?: string
  work?: ProjectedWork
  turn_id: string
  sequence: number
  kind: "progress" | "detail" | "status" | "answer" | "file" | "error"
  status?: Status
  text?: string
  file?: Attachment
}

export interface ProjectedResponse {
  prompt?: string
  parent_turn_id?: string
  created_at?: string
  turn_id: string
  status: Status
  model?: string
  engine?: Engine
  effort?: string
  title?: string
  role?: string
  events?: ProjectedEvent[]
  error?: { code: string; message: string }
}

export type Turn = ProjectedResponse

export interface TurnInput {
  prompt: string
  model?: string
  effort?: string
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

export type Engine = "claude" | "codex" | "grok" | "antigravity" | "dsh"

export interface ModelOption {
  id: string
  name: string
  custom?: boolean
  legacy?: boolean
  fast_mode?: boolean
  efforts?: string[]
  default_effort?: string
  hidden?: boolean
}

export interface ProviderCatalog {
  engine: Engine
  name: string
  available?: boolean
  revision?: number
  models: ModelOption[]
}

export interface Account {
  id: string
  pool_id: string
  engine_family: Engine
  auth_kind: "oauth_subscription" | "api_key"
  priority: number
  base_url: string
  status: string
  metadata: {
    label?: string
    reserve_micros?: number
    input_micros_per_million?: number
    output_micros_per_million?: number
  }
}

export interface Usage {
  cost_micros: number
  input_tokens: number
  output_tokens: number
  attempts: (Omit<Usage, "attempts"> & { id: string; engine: Engine; status: string })[]
}

export interface NetworkSettings {
  outbound_proxy: string
  allowed_hosts: string[]
  default_hosts: string[]
}

export interface RuntimeSettings {
  skills_dir: string
  memory_mb: number
  cpus: number
  idle_pause_minutes: number
  idle_stop_minutes: number
  auto_engine_order: string[]
}

export interface AccountTest {
  ok: boolean
  status_code: number
  latency_ms: number
  message: string
}

export type OAuthMode = "pkce" | "device" | "code"

export interface OAuthStart {
  pool_id: string
  engine_family: Engine
  mode?: OAuthMode
  label?: string
  authorize_url?: string
  token_url?: string
  device_url?: string
  client_id?: string
  client_secret?: string
  redirect_uri?: string
  scopes?: string[]
  base_url?: string
  priority?: number
}

export interface OAuthStartResult {
  callback_kind?: "code" | "url"
  flow_id: string
  mode: OAuthMode
  authorize_url?: string
  state?: string
  verification_uri?: string
  user_code?: string
  interval_seconds?: number
  expires_at: string
}

export interface OAuthComplete {
  flow_id: string
  callback_url?: string
  code?: string
  state?: string
}

export type ConnectedAccount =
  | { status: "pending"; interval_seconds?: number }
  | { status: "healthy"; account_id: string; engine_family: Engine }
