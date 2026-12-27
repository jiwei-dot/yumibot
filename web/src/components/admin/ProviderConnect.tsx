import { useState, type FormEvent } from "react"
import { admin, oauthCompletion } from "@/api/client"
import type { Account, OAuthFlow, Pool } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { AccountForm, accountFields } from "./AccountForm"
import { OAuthStep } from "./OAuthStep"
import type { Provider } from "./providers"

export interface Connection {
  provider: Provider
  kind: Account["auth_kind"]
  account?: Account
}

interface Props extends Connection {
  pools: Pool[]
  ensurePool: (id: string) => Promise<string>
  close: () => void
  saved: () => void
}

const methods = [
  ["pkce", "Browser OAuth"],
  ["device", "Device code"],
  ["token", "Import token"],
] as const

export function ProviderConnect({ provider, kind, account, pools, ensurePool, close, saved }: Props) {
  const subscription = kind === "oauth_subscription"
  const [method, setMethod] = useState<OAuthFlow["mode"] | "token">(subscription && !account ? "pkce" : "token")
  const [flow, setFlow] = useState<OAuthFlow>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const baseUrl = subscription ? provider.subscriptionUrl ?? provider.url : provider.url

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const data = new FormData(event.currentTarget)
    setError("")
    setBusy(true)
    try {
      if (flow) {
        const callback = String(data.get("callback") ?? "")
        const connected = await admin.completeOAuth(oauthCompletion(flow, callback))
        if (connected.status === "pending") {
          setError(`Authorization pending. Finish signing in and try again in ${flow.interval_seconds ?? 5} seconds.`)
          return
        }
        if (!connected.account_id) throw new Error("Authorization failed. Start over to try again.")
      } else {
        const destination = {
          engine_family: provider.id,
          base_url: String(data.get("url")).trim(),
          priority: Number(data.get("priority")),
          pool_id: await ensurePool(String(data.get("pool") ?? "")),
        }
        if (method !== "token") {
          setFlow(await admin.startOAuth({ ...destination, mode: method }))
          return
        }
        await admin.saveAccount({
          ...destination, auth_kind: kind, ...accountFields(data, subscription, account),
        }, !!account)
      }
      saved()
    } catch (error) {
      setError(error instanceof Error ? error.message : "Couldn’t connect this account.")
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open onOpenChange={open => { if (!open && !busy) close() }}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto rounded-2xl p-5 text-sm sm:p-6">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2 pr-6">
            <provider.icon className="size-5" /> {provider.name}
          </DialogTitle>
          <DialogDescription>
            {account ? "Edit account" : "Connect account"} · {subscription ? "Subscription" : "API Key"}
          </DialogDescription>
        </DialogHeader>
        <form onSubmit={submit}>
          <fieldset disabled={busy} className="grid min-w-0 gap-4 [&_label]:grid [&_label]:gap-1.5 [&_select]:h-9 [&_select]:rounded-md [&_select]:border [&_select]:bg-background [&_select]:px-2">
            {flow ? <OAuthStep flow={flow} /> : <>
              {subscription && !account && (
                <div className="flex flex-wrap gap-1 rounded-lg bg-muted p-1" role="group" aria-label="Connection method">
                  {methods.map(([id, name]) => (
                    <Button type="button" key={id} size="sm" variant={method === id ? "outline" : "ghost"}
                      aria-pressed={method === id} className="flex-1 px-2 text-xs"
                      onClick={() => { setMethod(id); setError("") }}>{name}</Button>
                  ))}
                </div>
              )}
              <div className="grid grid-cols-2 gap-3">
                <label className="min-w-0">Account pool
                  <select className="min-w-0" name="pool" defaultValue={account?.pool_id ?? pools.find(p => p.name === "Default")?.id}>
                    {!pools.length && <option value="">Default (new)</option>}
                    {pools.map(p => <option key={p.id} value={p.id}>{p.name}</option>)}
                  </select>
                </label>
                <label>Priority<Input name="priority" type="number" defaultValue={account?.priority ?? 0} required /></label>
              </div>
              <label>Base URL
                <Input type="url" name="url" defaultValue={account?.base_url ?? baseUrl} readOnly={!!account} required />
              </label>
              {method === "token" ? <AccountForm subscription={subscription} account={account} />
                : <p className="text-muted-foreground">{method === "device"
                  ? "Device sign-in requires a supported provider. You can also use browser OAuth or import a token."
                  : "Connect with your provider in a new tab, then return here to finish."}</p>}
            </>}
            {error && <p role="alert" className="text-destructive">{error}</p>}
            <DialogFooter>
              {flow && <Button type="button" variant="outline" onClick={() => { setFlow(undefined); setError("") }}>Start over</Button>}
              <Button type="button" variant="ghost" onClick={close}>Cancel</Button>
              <Button type="submit">{busy ? "Working…" : flow ? "Complete" : method === "token" ? "Save account" : "Connect"}</Button>
            </DialogFooter>
          </fieldset>
        </form>
      </DialogContent>
    </Dialog>
  )
}
