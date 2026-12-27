import type {
  Account, AccountTest, Attachment, Bootstrap, ConnectedAccount, Directory, NetworkSettings,
  OAuthComplete, OAuthFlow, OAuthStart, Pool, Quota, RuntimeSettings, Sandbox, Thread, Turn, TurnInput, Usage, User,
} from "./types"

const encode = encodeURIComponent
const oauthDiagnostics = new Set([
  "flow_not_found", "flow_expired", "callback_invalid", "callback_mismatch", "oauth_denied",
  "network_unreachable", "missing_client_secret", "invalid_grant", "invalid_client", "provider_rejected", "upstream_blocked",
])

async function request<T = void>(path: string, method = "GET", data?: unknown): Promise<T> {
  const multipart = data instanceof FormData
  const res = await fetch("/api" + path, {
    method,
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
        message = error.message
      }
    } catch { /* Never expose raw server errors. */ }
    throw new Error(message)
  }
  return payload ? JSON.parse(payload) : undefined as T
}

type Credentials = { email: string; password: string }

export const api = {
  login: (data: Credentials) => request("/auth/login", "POST", data),
  register: (data: Credentials & { username: string }) => request("/auth/register", "POST", data),
  logout: () => request("/auth/logout", "POST"),
  me: () => request<{ user: User }>("/auth/me"),
  bootstrap: () => request<Bootstrap>("/bootstrap"),
  threads: () => request<{ threads: Thread[] }>("/threads"),
  create: (title?: string) => request<{ thread: Thread }>("/threads", "POST", { title }),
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
  files: (path: string) => request<Directory>("/sandbox/files?path=" + encode(path)),
  download: (path: string) => "/api/sandbox/download?path=" + encode(path),
}

type Settings = Pick<Bootstrap, "policy" | "allowed_models">
type Credential = { api_key: string } | { access_token: string; refresh_token?: string }

export function oauthOptions(data: FormData) {
  const field = (key: string) => String(data.get(key) ?? "").trim() || undefined
  return {
    client_id: field("client_id"), client_secret: field("client_secret"),
    redirect_uri: field("redirect_uri"), token_url: field("token_url"),
  }
}

export function oauthCompletion(flow: OAuthFlow, input: string): OAuthComplete {
  const flow_id = flow.flow_id
  if (flow.mode === "device") return { flow_id }
  const code = input.trim()
  if (/^https?:\/\//i.test(code)) return { flow_id, callback_url: code }
  return { flow_id, code, state: flow.state }
}

export const admin = {
  policy: () => request<Settings>("/admin/policy"),
  savePolicy: (data: Settings) => request("/admin/policy", "PUT", data),
  users: () => request<{ users: User[] }>("/admin/users"),
  quota: (id: string, data: Quota) => request("/admin/quotas/" + encode(id), "PUT", data),
  defaultQuota: () => request<Quota>("/admin/quotas/default"),
  saveDefaultQuota: (data: Quota) => request("/admin/quotas/default", "PUT", data),
  network: () => request<NetworkSettings>("/admin/network"),
  saveNetwork: ({ outbound_proxy, allowed_hosts }: Omit<NetworkSettings, "default_hosts">) =>
    request("/admin/network", "PUT", { outbound_proxy, allowed_hosts }),
  runtime: () => request<RuntimeSettings>("/admin/runtime"),
  saveRuntime: (data: RuntimeSettings) => request("/admin/runtime", "PUT", data),
  startOAuth: (data: OAuthStart) => request<OAuthFlow>("/admin/oauth/start", "POST", data),
  completeOAuth: (data: OAuthComplete) => request<ConnectedAccount>("/admin/oauth/complete", "POST", data),
  testAccount: (id: string) => request<AccountTest>(`/admin/accounts/${encode(id)}/test`, "POST"),
  usage: () => request<{ usage: Usage }>("/admin/usage").then(result => result.usage),
  pools: () => request<{ pools: Pool[] }>("/admin/pools").then(result => result.pools),
  accounts: () => request<{ accounts: Account[] }>("/admin/accounts").then(result => result.accounts),
  savePool: (data: Pool, edit: boolean) => request("/admin/pools", edit ? "PUT" : "POST", data),
  saveAccount: (data: Account & { credential?: Credential }, edit: boolean) =>
    request("/admin/accounts", edit ? "PUT" : "POST", data),
  remove: (kind: "pools" | "accounts", id: string) =>
    request(`/admin/${kind}?id=${encode(id)}`, "DELETE"),
}
