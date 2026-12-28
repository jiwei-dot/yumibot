import type {
  Account, AccountTest, Attachment, AuthStatus, Bootstrap, CloudWorkspace, ConnectedAccount, CreatedInvite, CreateInvite,
  Directory, Engine, Invite, NetworkSettings, PairingTokenResponse, ProviderCatalog,
  OAuthComplete, OAuthStartResult, OAuthStart, Pool, QuotaSnapshot, RuntimeSettings, Sandbox, Thread,
  Turn, TurnInput, TurnUsageSummary, UsageSummary, User, UserQuota, UserStatus,
  WorkspaceRef, WorkspaceSelection, WorkspacesResponse,
} from "./types"

const encode = encodeURIComponent
const oauthDiagnostics = new Set([
  "antigravity_unavailable", "flow_not_found", "flow_expired", "callback_invalid", "callback_mismatch", "oauth_denied",
  "network_unreachable", "missing_client_secret", "invalid_grant", "invalid_client", "provider_rejected", "upstream_blocked", "rate_limited",
])

export class RequestError extends Error {
  readonly status: number
  constructor(message: string, status: number) {
    super(message)
    this.status = status
  }
}

async function request<T = void>(path: string, method = "GET", data?: unknown, signal?: AbortSignal): Promise<T> {
  const multipart = data instanceof FormData
  const res = await fetch("/api" + path, {
    method, signal,
    headers: data && !multipart ? { "Content-Type": "application/json" } : undefined,
    body: multipart ? data : JSON.stringify(data),
  })
  const payload = await res.text()
  if (!res.ok) {
    if (res.status === 401 && !path.startsWith("/auth/")) {
      window.dispatchEvent(new Event("session-expired"))
    }
    let message = "Couldn’t complete that request. Please try again."
    try {
      const error = JSON.parse(payload).error
      const signIn = path === "/admin/oauth/start" || path === "/admin/oauth/complete"
      if (typeof error?.message === "string" && !path.startsWith("/admin/accounts")
        && (!signIn || oauthDiagnostics.has(error.code))) {
        message = signIn ? error.message.replaceAll("System & Network", "Settings → Network") : error.message
      }
    } catch { /* Never expose raw server errors. */ }
    throw new RequestError(message, res.status)
  }
  if (!payload) return undefined as T
  try {
    return JSON.parse(payload)
  } catch {
    throw new Error("Couldn’t read the server response. Please try again.")
  }
}

type Credentials = { email: string; password: string }

function fileQuery(path: string, workspace?: WorkspaceRef | WorkspaceSelection) {
  const params = new URLSearchParams({ path })
  if (workspace?.kind) {
    params.set("workspace_kind", workspace.kind)
    if (workspace.id) params.set("workspace_id", workspace.id)
    if (workspace.device_id) params.set("device_id", workspace.device_id)
    if (workspace.root_id) params.set("root_id", workspace.root_id)
  }
  return params.toString()
}

export const api = {
  authStatus: () => request<AuthStatus>("/auth/status"),
  login: (data: Credentials) => request("/auth/login", "POST", data),
  register: (data: Credentials & { username: string; invite_code?: string }) => request("/auth/register", "POST", data),
  logout: () => request("/auth/logout", "POST"),
  me: () => request<{ user: User }>("/auth/me"),
  bootstrap: () => request<Bootstrap>("/bootstrap"),
  myUsage: () => request<QuotaSnapshot>("/usage/me"),
  myTurnUsage: (rootTurnId: string) => request<TurnUsageSummary>("/usage/me/turns/" + encode(rootTurnId)),
  workspaces: () => request<WorkspacesResponse>("/workspaces"),
  createCloudWorkspace: (name: string) => request<{ workspace: CloudWorkspace }>("/workspaces/cloud", "POST", { name }),
  renameCloudWorkspace: (id: string, name: string) =>
    request<{ workspace: CloudWorkspace }>("/workspaces/cloud/" + encode(id), "PUT", { name }),
  deleteCloudWorkspace: (id: string) => request("/workspaces/cloud/" + encode(id), "DELETE"),
  createPairingToken: (name?: string) => request<PairingTokenResponse>("/local/pair", "POST", name ? { name } : {}),
  revokeLocalDevice: (id: string) => request("/local/devices/" + encode(id), "DELETE"),
  threads: () => request<{ threads: Thread[] }>("/threads"),
  create: (title?: string, workspace?: WorkspaceSelection) =>
    request<{ thread: Thread }>("/threads", "POST", workspace ? { title, workspace } : { title }),
  remove: (id: string) => request("/threads/" + encode(id), "DELETE"),
  history: (id: string) => request<{ thread: Thread; turns: Turn[] }>("/threads/" + encode(id)),
  upload: async (id: string, file: File) => {
    const form = new FormData()
    form.set("file", file)
    const result = await request<{ attachment: Attachment }>(`/threads/${encode(id)}/attachments`, "POST", form)
    return result.attachment
  },
  send: (id: string, input: TurnInput) =>
    request<{ turn: Turn }>(`/threads/${encode(id)}/turns`, "POST", input),
  cancel: (id: string) => request(`/turns/${encode(id)}/cancel`, "POST"),
  sandbox: () => request<{ sandbox: Sandbox }>("/sandbox").then(result => result.sandbox),
  wake: () => request("/sandbox/wake", "POST"),
  reset: () => request("/sandbox/reset", "POST"),
  files: (path: string, workspace?: WorkspaceRef | WorkspaceSelection) =>
    request<Directory>("/sandbox/files?" + fileQuery(path, workspace)),
  download: (path: string, workspace?: WorkspaceRef | WorkspaceSelection) =>
    "/api/sandbox/download?" + fileQuery(path, workspace),
  media: (path: string, workspace?: WorkspaceRef | WorkspaceSelection) =>
    "/api/sandbox/media?" + fileQuery(path, workspace),
  source: (path: string, workspace?: WorkspaceRef | WorkspaceSelection) =>
    "/api/sandbox/source?" + fileQuery(path, workspace),
  attachmentPreview: (threadId: string, attachmentId: string) =>
    "/api/threads/" + encode(threadId) + "/attachments/" + encode(attachmentId) + "/preview",
  attachmentDownload: (threadId: string, attachmentId: string) =>
    "/api/threads/" + encode(threadId) + "/attachments/" + encode(attachmentId) + "/download",
  preview: (path: string, workspace?: WorkspaceRef | WorkspaceSelection) =>
    "/api/sandbox/preview?" + fileQuery(path, workspace),
}

type Settings = Pick<Bootstrap, "policy">
type Credential = { api_key: string } | { access_token: string; refresh_token?: string }

export function oauthCompletion(flow: OAuthStartResult, input: string): OAuthComplete {
  const flow_id = flow.flow_id
  if (flow.mode === "device") return { flow_id }
  const code = input.trim()
  if (/^https?:\/\//i.test(code)) return { flow_id, callback_url: code }
  return { flow_id, code, state: flow.state }
}

interface UsageQuery {
  user_id?: string
  engine?: string
  model?: string
  from?: string
  until?: string
  limit?: number
  cursor?: string
}

export const admin = {
  policy: () => request<Settings>("/admin/policy"),
  savePolicy: ({ policy }: Settings) => request("/admin/policy", "PUT", { policy }),
  providerModels: (engine: Engine, refresh?: boolean) =>
    request<ProviderCatalog>(`/admin/providers/${encode(engine)}/models${refresh ? "?refresh=1" : ""}`),
  saveProviderModels: ({ engine, revision, models }: ProviderCatalog) =>
    request<ProviderCatalog>(`/admin/providers/${engine}/models`, "PUT", {
      revision: revision ?? 0,
      hidden_models: models.filter(model => model.hidden).map(model => model.id),
      custom_models: models.filter(model => model.custom).map(({ id, name }) => ({ id, name: name === id ? undefined : name })),
    }),
  invites: () => request<{ invites: Invite[] }>("/admin/invites").then(r => r.invites),
  createInvite: (data: CreateInvite) => request<CreatedInvite>("/admin/invites", "POST", data),
  revokeInvite: (id: string) => request("/admin/invites/" + encode(id), "DELETE"),
  users: () => request<{ users: User[] }>("/admin/users"),
  setUserStatus: (userId: string, status: UserStatus) =>
    request<{ user: User }>(`/admin/users/${encode(userId)}/status`, "PUT", { status }),
  quota: (id: string, data: UserQuota) => request<{ quota: UserQuota } | undefined>("/admin/quotas/" + encode(id), "PUT", data),
  resetQuota: (id: string) => request("/admin/quotas/" + encode(id), "DELETE"),
  defaultQuota: () => request<UserQuota>("/admin/quotas/default"),
  saveDefaultQuota: (data: UserQuota) => request("/admin/quotas/default", "PUT", data),
  network: () => request<NetworkSettings>("/admin/network"),
  saveNetwork: ({ outbound_proxy, allowed_hosts }: Omit<NetworkSettings, "default_hosts">) =>
    request("/admin/network", "PUT", { outbound_proxy, allowed_hosts }),
  runtime: () => request<RuntimeSettings>("/admin/runtime"),
  saveRuntime: (data: RuntimeSettings) => request("/admin/runtime", "PUT", data),
  startOAuth: (data: OAuthStart, signal?: AbortSignal) =>
    request<OAuthStartResult>("/admin/oauth/start", "POST", data, signal),
  async completeOAuth(data: OAuthComplete, signal?: AbortSignal) {
    const result = await request<ConnectedAccount>("/admin/oauth/complete", "POST", data, signal)
    if (result?.status === "pending" || (result?.status === "healthy" && result.account_id)) return result
    throw new Error("Authorization failed. Start a new sign-in.")
  },
  testAccount: (id: string) => request<AccountTest>(`/admin/accounts/${encode(id)}/test`, "POST"),
  usage: (params: UsageQuery = {}) => {
    const query = new URLSearchParams()
    for (const [key, value] of Object.entries(params)) {
      if (value != null && value !== "") query.set(key, String(value))
    }
    return request<{ usage: UsageSummary }>("/admin/usage" + (query.size ? "?" + query : "")).then(r => r.usage)
  },
  pools: () => request<{ pools: Pool[] }>("/admin/pools").then(result => result.pools),
  accounts: () => request<{ accounts: Account[] }>("/admin/accounts").then(result => result.accounts),
  savePool: (data: Pool, edit: boolean) => request("/admin/pools", edit ? "PUT" : "POST", data),
  saveAccount: (data: Account & { credential?: Credential }, edit: boolean) =>
    request("/admin/accounts", edit ? "PUT" : "POST", data),
  remove: (kind: "pools" | "accounts", id: string) =>
    request(`/admin/${kind}?id=${encode(id)}`, "DELETE"),
}

// Schedule each poll after the previous response so requests never overlap.
export function pollDevice(flow: OAuthStartResult, connected: () => void, failed: (message: string) => void) {
  const controller = new AbortController()
  const { signal } = controller
  let interval = flow.interval_seconds ?? 5
  let timer = setTimeout(poll, Math.max(3, interval) * 1000)

  async function poll() {
    try {
      const result = await admin.completeOAuth({ flow_id: flow.flow_id }, signal)
      if (signal.aborted) return
      if (result.status !== "pending") return connected()
      interval = result.interval_seconds ?? interval
      timer = setTimeout(poll, Math.max(3, interval) * 1000)
    } catch (error) {
      if (!signal.aborted) failed(error instanceof Error ? error.message : "Couldn’t confirm sign-in.")
    }
  }

  return () => {
    clearTimeout(timer)
    controller.abort()
  }
}
