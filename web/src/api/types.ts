export interface AuthStatus {
  initialized: boolean
}

export type UserStatus = "active" | "disabled"
export type QuotaPreset = "invited" | "trusted" | "admin" | "custom"
export type AccessScope = "owner_only" | "shared"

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
  status?: UserStatus
  quota?: UserQuota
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

export type WorkspaceKind = "none" | "cloud" | "local"
export type WorkspaceAccessMode = "read_only" | "read_write"

export interface WorkspaceRef {
  kind: WorkspaceKind
  id?: string
  name?: string
  device_id?: string
  device_name?: string
  root_id?: string
  access_mode?: WorkspaceAccessMode
  online?: boolean
}

export interface WorkspaceSelection {
  kind: WorkspaceKind
  id?: string
  device_id?: string
  root_id?: string
}

export interface CloudWorkspace {
  id: string
  name: string
  created_at?: string
  updated_at?: string
}

export interface LocalRoot {
  id: string
  name: string
  access_mode: WorkspaceAccessMode
}

export interface LocalDevice {
  id: string
  name: string
  platform?: string
  online: boolean
  roots?: LocalRoot[]
  last_seen_at?: string
  created_at?: string
}

export interface PairingTokenResponse {
  token: string
  expires_at: string
  command: string
}

export interface WorkspacesResponse {
  cloud: CloudWorkspace[]
  devices: LocalDevice[]
}

export interface Thread {
  id: string
  title: string
  status?: Status
  revision?: number
  workspace?: WorkspaceRef
}

export interface Attachment {
  attachment_id: string
  name: string
  size_bytes: number
}

export type Status = "pending" | "running" | "waiting_for_user" | "succeeded" | "failed" | "canceled"

export interface ProjectedWork {
  id?: string
  kind: "reasoning" | "command" | "file" | "tool" | "delegation" | "commentary"
  phase?: "running" | "succeeded" | "failed" | "canceled"
  name?: string
  target?: string
}

export interface ProjectedHandoff {
  reason: string
  instruction: string
  open_desktop: boolean
}

export interface ProjectedDeliverable {
  path: string
  name: string
  size_bytes: number
  kind: "image" | "video" | "audio" | "pdf" | "html" | "markdown" | "code" | "file"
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
  handoff?: ProjectedHandoff
  deliverables?: ProjectedDeliverable[]
}

export interface ProjectedError {
  code: string
  message: string
  retry_after_seconds?: number
  next_release_at?: string
}

export interface ProjectedResponse {
  prompt?: string
  thread_id?: string
  thread_status?: Status
  thread_revision?: number
  parent_turn_id?: string
  review_of_turn_id?: string
  resume_of_turn_id?: string
  attachments?: Attachment[]
  created_at?: string
  turn_id: string
  status: Status
  model?: string
  engine?: Engine
  effort?: string
  title?: string
  role?: string
  events?: ProjectedEvent[]
  error?: ProjectedError
}

export type Turn = ProjectedResponse

export interface TurnInput {
  prompt: string
  model?: string
  effort?: string
  attachment_ids?: string[]
  review_of_turn_id?: string
  resume_of_turn_id?: string
}

export interface UserQuota {
  revision?: number
  status?: UserStatus
  preset?: QuotaPreset
  rolling_5h_micros?: number | null
  rolling_7d_micros?: number | null
  rolling_30d_micros?: number | null
  root_budget_micros?: number | null
  max_active_roots?: number | null
  max_parallel_requests?: number | null
  allow_api_fallback?: boolean
  allowed_models?: string[]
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
  supports_cloud_files?: boolean
  supports_local_mcp?: boolean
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
    access_scope?: AccessScope
    shared_5h_micros?: number | null
    shared_7d_micros?: number | null
    owner_reserve_percent?: number
    max_parallel_requests?: number
    reserve_micros?: number
    input_micros_per_million?: number
    output_micros_per_million?: number
  }
}

export interface QuotaWindowSnapshot {
  kind: string
  limit_micros: number
  used_micros: number
  reserved_micros: number
  remaining_micros: number
  unlimited?: boolean
  next_release_at?: string
}

interface UsageTotals {
  input_tokens: number
  cached_input_tokens: number
  cache_creation_tokens: number
  output_tokens: number
  reasoning_tokens: number
  api_cost_micros: number
  equivalent_cost_micros: number
  budget_charge_micros: number
}

interface CounterSnapshot {
  used: number
  limit: number
  unlimited?: boolean
}

export interface QuotaSnapshot {
  as_of: string
  status: UserStatus
  preset?: QuotaPreset
  windows: QuotaWindowSnapshot[]
  requests: CounterSnapshot
  active_roots: CounterSnapshot
  today: UsageTotals
}

export interface TurnUsageSummary extends UsageTotals {
  root_turn_id: string
  reserved_micros: number
  attempts: number
  updated_at?: string
  cost_source?: string
}

export interface UsageBucket extends UsageTotals {
  key: string
  label?: string
  attempts: number
  reserved_micros: number
}

interface AdminTotals {
  cost_micros: number
  input_tokens: number
  output_tokens: number
  cached_input_tokens?: number
  cache_creation_tokens?: number
  reasoning_tokens?: number
  equivalent_cost_micros?: number
  budget_charge_micros?: number
  reserved_micros?: number
}

export interface AttemptSummary extends AdminTotals {
  id: string
  engine: Engine
  status: string
  auth_kind: Account["auth_kind"]
  user_id?: string
  model?: string
  effort?: string
  cost_source?: string
  created_at?: string
}

export interface UsageSummary extends AdminTotals {
  unpriced_attempts?: number
  unmetered_attempts?: number
  by_user?: UsageBucket[]
  by_engine?: UsageBucket[]
  by_model?: UsageBucket[]
  next_cursor?: string
  attempts: AttemptSummary[]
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
