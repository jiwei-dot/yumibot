import { useState, type FormEvent } from "react"
import { toast } from "sonner"
import { admin } from "@/api/client"
import type { Account, Pool } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { reportError } from "@/lib/utils"

interface Props {
  pool: Pool
  account?: Account
  cancel: () => void
  saved: () => void
}

const rates = [
  ["reserve_micros", "Request reserve"],
  ["input_micros_per_million", "Input per 1M"],
  ["output_micros_per_million", "Output per 1M"],
] as const

export function AccountForm({ pool, account, cancel, saved }: Props) {
  const [kind, setKind] = useState<Account["auth_kind"]>(account?.auth_kind ?? "oauth_subscription")
  const [busy, setBusy] = useState(false)
  const subscription = kind === "oauth_subscription"

  async function submit(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    const form = new FormData(e.currentTarget)
    const value = (key: string) => String(form.get(key) ?? "").trim()
    const secret = value("secret")
    if (value("refresh") && !secret) {
      toast.error("Include the access token when replacing a refresh token.")
      return
    }
    const credential = !secret ? undefined : subscription
      ? { access_token: secret, refresh_token: value("refresh") || undefined }
      : { api_key: secret }
    setBusy(true)
    try {
      await admin.saveAccount({
        id: account?.id ?? crypto.randomUUID(),
        pool_id: pool.id,
        auth_kind: kind,
        engine_family: account?.engine_family ?? value("engine"),
        base_url: value("url"),
        priority: Number(value("priority")),
        status: value("status"),
        metadata: Object.fromEntries(rates.map(([key]) => [key, Math.round(Number(value(key)) * 1e6)])),
        credential,
      }, !!account)
      saved()
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  return (
    <form onSubmit={submit} className="grid gap-3 rounded-xl bg-muted p-4 [&_label]:grid [&_label]:gap-1.5 [&_select]:h-9 [&_select]:rounded-md [&_select]:border [&_select]:bg-background [&_select]:px-2">
      <h4 className="font-medium">{account ? "Edit account" : "New account"} · {pool.name}</h4>
      <div className="grid gap-3 sm:grid-cols-2">
        <label>Engine
          <select name="engine" disabled={!!account} defaultValue={account?.engine_family}>
            {["claude", "codex", "grok", "gemini"].map(engine => <option key={engine}>{engine}</option>)}
          </select>
        </label>
        <label>Access
          <select disabled={!!account} value={kind} onChange={e => setKind(e.target.value as Account["auth_kind"])}>
            <option value="oauth_subscription">Subscription</option><option value="api_key">API key</option>
          </select>
        </label>
      </div>
      <label>Base URL<Input type="url" name="url" defaultValue={account?.base_url} readOnly={!!account} required /></label>
      <div className="grid gap-3 sm:grid-cols-2">
        <label>Priority<Input name="priority" type="number" defaultValue={account?.priority ?? 0} required /></label>
        <label>Status
          <select name="status" defaultValue={account?.status}>
            <option value="healthy">Healthy</option><option value="disabled">Disabled</option>
            {account?.status === "unhealthy" && <option value="unhealthy">Unhealthy</option>}
          </select>
        </label>
      </div>
      <fieldset className="grid gap-2 sm:grid-cols-3">
        <legend className="mb-2">Pricing in USD</legend>
        {rates.map(([key, title]) => (
          <label key={key} className="text-xs">{title}
            <Input type="number" name={key} step="0.000001" required
              min={!subscription && key === "reserve_micros" ? 0.000001 : 0}
              defaultValue={(account?.metadata?.[key] ?? 0) / 1e6} />
          </label>
        ))}
      </fieldset>
      <label>{subscription ? "Access token" : "API key"}
        <Input key={kind} type="password" name="secret" autoComplete="new-password" required={!account}
          placeholder={account ? "Leave empty to keep existing credentials" : ""} />
      </label>
      {subscription && <label>Refresh token (optional)
        <Input type="password" name="refresh" autoComplete="new-password" />
      </label>}
      <div className="flex justify-end gap-2">
        <Button type="button" variant="ghost" onClick={cancel} disabled={busy}>Cancel</Button>
        <Button disabled={busy}>Save account</Button>
      </div>
    </form>
  )
}
