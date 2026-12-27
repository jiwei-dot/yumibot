import type { Account } from "@/api/types"
import { Input } from "@/components/ui/input"

const pricing = [
  ["reserve_micros", "Request reserve ($)"],
  ["input_micros_per_million", "Input per 1M ($)"],
  ["output_micros_per_million", "Output per 1M ($)"],
] as const

interface Props {
  subscription: boolean
  account?: Account
}

export function AccountForm({ subscription, account }: Props) {
  return (
    <>
      <label>{subscription ? "Access token" : "API Key"}
        <Input autoFocus={!account} type="password" name="secret" autoComplete="new-password" required={!account}
          pattern=".*\S.*" placeholder={account ? "Leave empty to keep existing credentials" : ""} />
      </label>
      {subscription && <label>Refresh token (optional)
        <Input type="password" name="refresh" autoComplete="new-password" />
      </label>}
      {!subscription && <div className="grid gap-3 sm:grid-cols-3">
        {pricing.map(([key, title]) => (
          <label key={key} className="text-xs">{title}
            <Input type="number" name={key} step="0.000001" required
              min={key === "reserve_micros" ? 0.000001 : 0}
              defaultValue={account ? (account.metadata?.[key] ?? 0) / 1e6 : key === "reserve_micros" ? "0.50" : 0} />
          </label>
        ))}
      </div>}
      {account && <label>Status
        <select name="status" defaultValue={account.status}>
          <option value="healthy">Healthy</option><option value="disabled">Disabled</option>
          {account.status === "unhealthy" && <option value="unhealthy">Unhealthy</option>}
        </select>
      </label>}
    </>
  )
}

export function accountFields(data: FormData, subscription: boolean, account?: Account) {
  const secret = String(data.get("secret") ?? "").trim()
  const refresh = String(data.get("refresh") ?? "").trim()
  if (refresh && !secret) throw new Error("Include the access token when replacing a refresh token.")
  const credential = !secret ? undefined : subscription
    ? { access_token: secret, refresh_token: refresh || undefined }
    : { api_key: secret }
  return {
    id: account?.id ?? crypto.randomUUID(),
    status: String(data.get("status") ?? "healthy"),
    metadata: subscription ? account?.metadata ?? {} : Object.fromEntries(
      pricing.map(([key]) => [key, Math.round(Number(data.get(key)) * 1e6)]),
    ),
    credential,
  }
}
