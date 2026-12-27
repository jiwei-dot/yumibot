import { useId, useState, type FormEvent, type RefObject } from "react"
import { admin } from "@/api/client"
import type { Account } from "@/api/types"
import { Button } from "@/components/ui/button"
import { AdvancedSettings } from "@/components/settings/AdvancedSettings"
import { useSearchTarget } from "@/components/settings/SettingsLayout"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Input } from "@/components/ui/input"
import type { ConnectionProps } from "@/components/providers/providers"
import { UnitInput } from "./UnitInput"

const pricing = [
  ["reserve_micros", "Request reserve"],
  ["input_micros_per_million", "Input per 1M"],
  ["output_micros_per_million", "Output per 1M"],
] as const

interface Fields {
  keyRef: RefObject<HTMLInputElement | null>
  subscription: boolean
  account?: Account
}

function Credentials({ subscription, account, keyRef }: Fields) {
  return (
    <>
      <Label>{subscription ? "Access token" : "API key"}
        <Input ref={keyRef} type="password" name="secret" autoComplete="new-password" required={!account}
          pattern=".*\S.*" placeholder={account ? "Leave empty to keep existing credentials" : "Paste your API key"} />
      </Label>
      {subscription && <Label>Refresh token (optional)
        <Input type="password" name="refresh" autoComplete="new-password" />
      </Label>}
      {account && <div className="grid gap-1.5">
        <Label htmlFor="account-status">Status</Label>
        <Select name="status" defaultValue={account.status}>
          <SelectTrigger size="sm" id="account-status" className="w-full"><SelectValue /></SelectTrigger>
          <SelectContent>
            <SelectItem value="healthy">Connected</SelectItem>
            <SelectItem value="disabled">Disabled</SelectItem>
            {account.status === "unhealthy" && <SelectItem value="unhealthy">Needs attention</SelectItem>}
          </SelectContent>
        </Select>
      </div>}
    </>
  )
}

function AccountPricing({ account }: { account?: Account }) {
  return (
    <div className="grid gap-3 grid-cols-[repeat(auto-fit,minmax(7.5rem,1fr))]">
      {(account ? pricing : pricing.slice(0, 1)).map(([key, title]) => {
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

function accountFields(data: FormData, subscription: boolean, account?: Account) {
  const secret = String(data.get("secret") ?? "").trim()
  const refresh = String(data.get("refresh") ?? "").trim()
  if (refresh && !secret) throw new Error("Include the access token when replacing a refresh token.")
  const credential = !secret ? undefined : subscription
    ? { access_token: secret, refresh_token: refresh || undefined }
    : { api_key: secret }
  return {
    id: account?.id ?? crypto.randomUUID(),
    status: String(data.get("status") ?? "healthy"),
    metadata: subscription ? account?.metadata ?? {} : { ...account?.metadata, ...Object.fromEntries(
      pricing.map(([key]) => [key, Math.round(Number(data.get(key)) * 1e6)]),
    ) },
    credential,
  }
}

interface Props extends ConnectionProps {
  account?: Account
  close?: () => void
}

export function AccountForm({ provider, account, pools, ensurePool, close, saved }: Props) {
  const poolId = useId()
  const options = account ? undefined : provider.engine + ":advanced"
  const keyRef = useSearchTarget<HTMLInputElement>(account ? undefined : provider.engine + ":key")
  const optionsRef = useSearchTarget<HTMLDivElement>(options)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const [dirty, setDirty] = useState(false)
  const subscription = account?.auth_kind === "oauth_subscription"
  const pool = account?.pool_id ?? pools.find(p => p.name === "Default")?.id ?? pools[0]?.id

  function checkChanges(form: HTMLFormElement) {
    const data = new FormData(form)
    const changed = Array.from(form.querySelectorAll("input")).some(input =>
      input.name && input.value !== input.defaultValue)
    setDirty(account ? changed || data.get("status") !== account.status || data.get("pool") !== pool
      : !!String(data.get("secret") ?? "").trim())
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!dirty || busy) return
    const data = new FormData(event.currentTarget)
    setError("")
    setBusy(true)
    try {
      await admin.saveAccount({
        ...accountFields(data, subscription, account),
        auth_kind: account?.auth_kind ?? "api_key",
        engine_family: provider.engine,
        base_url: String(data.get("url")).trim(),
        priority: Number(data.get("priority")),
        pool_id: await ensurePool(String(data.get("pool") ?? pool ?? "")),
      }, !!account)
      saved()
    } catch (error) {
      setError(error instanceof Error ? error.message : "Couldn’t save this account.")
    } finally {
      setBusy(false)
    }
  }

  return (
    <form onSubmit={submit} onChange={event => checkChanges(event.currentTarget)}>
      <fieldset disabled={busy} className="grid min-w-0 gap-3 [&_label]:grid [&_label]:gap-1.5">
        <Credentials keyRef={keyRef} subscription={subscription} account={account} />
        {/* Keep defaults and edits in FormData while collapsed. */}
        <div ref={optionsRef} tabIndex={-1} className="rounded-lg outline-none focus:ring-2 focus:ring-ring/40">
          <AdvancedSettings target={options} keepMounted>
            <div className="grid gap-4 pt-3">
              <Label>Base URL
                <Input type="url" name="url" className="font-mono" defaultValue={account?.base_url ?? provider.apiUrl}
                  readOnly={!!account} required />
              </Label>
              <div className="grid grid-cols-2 gap-3">
                <Label>Priority<Input name="priority" type="number" defaultValue={account?.priority ?? 0} required /></Label>
                <div className="grid min-w-0 gap-1.5">
                  <Label htmlFor={poolId}>Pool</Label>
                  <Select key={pool} name="pool" defaultValue={pool} disabled={!pools.length}>
                    <SelectTrigger size="sm" id={poolId} className="w-full"><SelectValue placeholder="Default (new)" /></SelectTrigger>
                    <SelectContent>
                      {pools.map(p => <SelectItem key={p.id} value={p.id}>{p.name}</SelectItem>)}
                    </SelectContent>
                  </Select>
                </div>
              </div>
              {!subscription && <AccountPricing account={account} />}
            </div>
          </AdvancedSettings>
        </div>
        {error && <p role="alert" className="text-destructive wrap-anywhere">{error}</p>}
        <div className="flex justify-end gap-2">
          {close && <Button type="button" variant="ghost" onClick={close}>Cancel</Button>}
          <Button type="submit" disabled={!dirty || busy}>{busy ? "Saving…" : account ? "Save changes" : "Save key"}</Button>
        </div>
      </fieldset>
    </form>
  )
}
