import { useState, type FormEvent } from "react"
import { ChevronDown } from "lucide-react"
import { toast } from "sonner"
import { admin, oauthCompletion, oauthOptions } from "@/api/client"
import type { Account, OAuthFlow, Pool } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { Label } from "@/components/ui/label"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { AccountForm, AccountPricing, accountFields } from "./AccountForm"
import { OAuthStep } from "./OAuthStep"
import type { Provider } from "./providers"

export interface Connection {
  provider: Provider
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

export function ProviderConnect({ provider, account, pools, ensurePool, close, saved }: Props) {
  const [kind, setKind] = useState<Account["auth_kind"]>(account?.auth_kind ?? "api_key")
  const [advanced, setAdvanced] = useState(false)
  const [method, setMethod] = useState<OAuthFlow["mode"] | "token">(account ? "token" : "pkce")
  const [flow, setFlow] = useState<OAuthFlow>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const subscription = kind === "oauth_subscription"
  const manual = !subscription || method === "token"
  const pool = account?.pool_id ?? pools.find(p => p.name === "Default")?.id ?? pools[0]?.id
  const supportsDevice = ["grok", "gemini"].includes(provider.id)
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
          setError(`Authorization pending. Finish signing in and try again in ${connected.interval_seconds ?? flow.interval_seconds ?? 5} seconds.`)
          return
        }
        if (!connected.account_id) throw new Error("Authorization failed. Start over to try again.")
      } else {
        const destination = {
          engine_family: provider.id,
          base_url: String(data.get("url")).trim(),
          priority: Number(data.get("priority")),
          pool_id: await ensurePool(String(data.get("pool") ?? pool ?? "")),
        }
        if (subscription && method !== "token") {
          setFlow(await admin.startOAuth({
            ...destination, mode: method, ...oauthOptions(data),
            base_url: destination.base_url === baseUrl ? undefined : destination.base_url,
          }))
          return
        }
        await admin.saveAccount({
          ...destination, auth_kind: kind, ...accountFields(data, subscription, account),
        }, !!account)
      }
      saved()
    } catch (error) {
      const message = error instanceof Error ? error.message : "Couldn’t connect this account."
      setError(message)
      toast.error(message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open onOpenChange={open => { if (!open && !busy) close() }}>
      <DialogContent className="max-h-[90dvh] overflow-y-auto rounded-xl bg-card p-5 text-[13px]">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2 pr-6">
            <provider.icon className="size-5" /> {provider.name}
          </DialogTitle>
          <DialogDescription className="text-xs">
            {account ? `Edit ${subscription ? "subscription" : "API key"}` : "Choose how to connect this account."}
          </DialogDescription>
        </DialogHeader>
        <form onSubmit={submit}>
          <fieldset disabled={busy} className="grid min-w-0 gap-4 [&_label]:grid [&_label]:gap-1.5">
            {flow ? <OAuthStep flow={flow} /> : <>
              {!account && <Tabs value={kind} onValueChange={value => {
                setKind(value === "api_key" ? "api_key" : "oauth_subscription")
                setError("")
              }}>
                <TabsList aria-label="Account type" className="w-full group-data-[orientation=horizontal]/tabs:h-8">
                  <TabsTrigger value="api_key">API Key</TabsTrigger>
                  <TabsTrigger value="oauth_subscription">Subscription</TabsTrigger>
                </TabsList>
              </Tabs>}
              {subscription && !account && (
                <div className="flex flex-wrap gap-1" role="group" aria-label="Connection method">
                  {methods.filter(([id]) => id !== "device" || supportsDevice || advanced || method === id).map(([id, name]) => (
                    <Button type="button" key={id} size="sm" variant={method === id ? "outline" : "ghost"}
                      aria-pressed={method === id} className="flex-1 px-2 text-xs"
                      onClick={() => { setMethod(id); setError("") }}>{name}</Button>
                  ))}
                </div>
              )}
              {manual ? <AccountForm key={kind} subscription={subscription} account={account} />
                : <p className="text-muted-foreground">{method === "device"
                  ? "Get a code to sign in on another device. Some providers only support browser sign-in."
                  : provider.id === "grok" ? "Sign in with Grok in a new tab. If browser sign-in is unavailable, try Device code."
                  : "Sign in with your provider in a new tab, then return here to finish."}</p>}
              <Collapsible open={advanced} onOpenChange={setAdvanced}>
                <CollapsibleTrigger asChild>
                  <Button type="button" size="sm" variant="ghost" className="group -ml-2">
                    Advanced <ChevronDown className="transition-transform group-data-[state=open]:rotate-180" />
                  </Button>
                </CollapsibleTrigger>
                {/* Keep defaults and edits in FormData when the section is closed. */}
                <CollapsibleContent forceMount onInvalid={() => setAdvanced(true)}
                  className="grid gap-4 pt-3 data-[state=closed]:hidden">
                  {!manual && <>
                    {provider.id === "gemini" && <p className="text-xs text-muted-foreground">
                      For a Google desktop OAuth client, enter its matching Client ID and Client Secret together.
                    </p>}
                    <Label>Client ID<Input name="client_id" autoComplete="off" /></Label>
                    <Label>Client Secret<Input name="client_secret" type="password" autoComplete="new-password" /></Label>
                    {method === "pkce" && <Label>Redirect URI<Input name="redirect_uri" type="url" /></Label>}
                    <Label>Token URL<Input name="token_url" type="url" /></Label>
                  </>}
                  <Label>Base URL
                    <Input key={kind} type="url" name="url" className="font-mono tabular-nums" defaultValue={account?.base_url ?? baseUrl} readOnly={!!account} required />
                  </Label>
                  <div className="grid grid-cols-2 gap-3">
                    <div className="grid min-w-0 gap-1.5">
                      <Label htmlFor="account-pool">Account pool</Label>
                      <Select key={pool} name="pool" defaultValue={pool} disabled={!pools.length}>
                        <SelectTrigger size="sm" id="account-pool" className="w-full"><SelectValue placeholder="Default (new)" /></SelectTrigger>
                        <SelectContent>
                          {pools.map(p => <SelectItem key={p.id} value={p.id}>{p.name}</SelectItem>)}
                        </SelectContent>
                      </Select>
                    </div>
                    <Label>Priority<Input name="priority" className="font-mono tabular-nums" type="number" defaultValue={account?.priority ?? 0} required /></Label>
                  </div>
                  {!subscription && <AccountPricing account={account} />}
                </CollapsibleContent>
              </Collapsible>
            </>}
            {error && <p role="alert" className="text-destructive">{error}</p>}
            <DialogFooter>
              {flow && <Button type="button" variant="outline" onClick={() => { setFlow(undefined); setError("") }}>Start over</Button>}
              <Button type="button" variant="ghost" onClick={close}>Cancel</Button>
              <Button type="submit">{busy ? "Working…" : flow ? "Complete" : manual ? "Save account" : "Connect"}</Button>
            </DialogFooter>
          </fieldset>
        </form>
      </DialogContent>
    </Dialog>
  )
}
