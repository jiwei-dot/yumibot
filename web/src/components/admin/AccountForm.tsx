import type { Account } from "@/api/types"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Input } from "@/components/ui/input"
import { UnitInput } from "./UnitInput"

const pricing = [
  ["reserve_micros", "Request reserve"],
  ["input_micros_per_million", "Input per 1M"],
  ["output_micros_per_million", "Output per 1M"],
] as const

interface Props {
  subscription: boolean
  account?: Account
}

export function AccountForm({ subscription, account }: Props) {
  return (
    <>
      <Label>{subscription ? "Access token" : "API Key"}
        <Input autoFocus={!account} type="password" name="secret" autoComplete="new-password" required={!account}
          pattern=".*\S.*" placeholder={account ? "Leave empty to keep existing credentials" : ""} />
      </Label>
      {subscription && <Label>Refresh token (optional)
        <Input type="password" name="refresh" autoComplete="new-password" />
      </Label>}
      {account && <div className="grid gap-1.5">
        <Label htmlFor="account-status">Status</Label>
        <Select name="status" defaultValue={account.status}>
          <SelectTrigger size="sm" id="account-status" className="w-full"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value="healthy">Healthy</SelectItem>
            <SelectItem value="disabled">Disabled</SelectItem>
            {account.status === "unhealthy" && <SelectItem value="unhealthy">Unhealthy</SelectItem>}
          </SelectContent>
        </Select>
      </div>}
    </>
  )
}

export function AccountPricing({ account }: { account?: Account }) {
  return (
    <div className="grid gap-3 sm:grid-cols-3">
      {pricing.map(([key, title]) => {
        const reserve = key === "reserve_micros"
        const amount = account?.metadata?.[key]
        return (
          <Label key={key} className="text-xs">{title}
            <UnitInput currency name={key} step="0.000001" required min={reserve ? 0.000001 : 0}
              defaultValue={amount ? amount / 1e6 : reserve ? "0.50" : 0} />
          </Label>
        )
      })}
    </div>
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
