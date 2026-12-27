import { useState } from "react"
import { ChevronDown, Plus } from "lucide-react"
import { toast } from "sonner"
import { admin } from "@/api/client"
import type { Account, AccountTest, Pool } from "@/api/types"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { Confirm } from "@/components/ui/confirm"
import { AccountPools } from "./AccountPools"
import { ProviderConnect, type Connection } from "./ProviderConnect"
import { providers } from "./providers"
import { SettingSection } from "./SettingSection"
import { useSettings } from "./useSettings"

async function inventory() {
  const [pools, accounts] = await Promise.all([admin.pools(), admin.accounts()])
  return { pools: pools ?? [], accounts: accounts ?? [] }
}

function AccountRow({ account, pool, edit, refresh }: {
  account: Account
  pool?: Pool
  edit: () => void
  refresh: () => void
}) {
  const [result, setResult] = useState<AccountTest>()
  const [busy, setBusy] = useState(false)

  async function test() {
    setBusy(true)
    setResult(undefined)
    try {
      setResult(await admin.testAccount(account.id))
    } catch {
      setResult({ ok: false, message: "Test failed. Try again.", latency_ms: 0, status_code: 0 })
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="flex flex-wrap items-center gap-2 py-3">
      <div className="mr-auto min-w-0 space-y-1">
        <div className="flex flex-wrap items-center gap-2">
          <span className="font-medium">{account.auth_kind === "api_key" ? "API key" : "Subscription"}</span>
          <Badge variant="secondary" className="capitalize">{account.status}</Badge>
          {result?.ok && <Badge role="status" className="bg-emerald-500/10 text-emerald-700 dark:text-emerald-400">
            OK · {result.latency_ms} ms
          </Badge>}
        </div>
        <p className="text-xs text-muted-foreground wrap-anywhere">
          {pool?.name ?? account.pool_id} · Priority {account.priority} · {account.id.slice(0, 8)}
        </p>
      </div>
      <div className="ml-auto flex gap-1">
        <Button variant="outline" size="xs" disabled={busy} onClick={test}>{busy ? "Testing…" : "Test"}</Button>
        <Button variant="ghost" size="xs" onClick={edit}>Edit</Button>
        <Confirm title="Delete this account?" description="This change is permanent." action="Delete"
          onConfirm={async () => { await admin.remove("accounts", account.id); refresh() }}>
          <Button variant="ghost" size="xs" className="text-destructive">Delete</Button>
        </Confirm>
      </div>
      {result && !result.ok && <p role="alert" className="w-full text-xs text-destructive wrap-anywhere">
        {result.status_code > 0 && `HTTP ${result.status_code} · `}{result.message || "Connection failed"}
      </p>}
    </div>
  )
}

export function ProviderHub() {
  const { data, setData, refresh, fallback } = useSettings(inventory)
  const [connection, setConnection] = useState<Connection>()

  async function ensurePool(id: string) {
    if (id) return id
    const pool: Pool = { id: crypto.randomUUID(), name: "Default" }
    await admin.savePool(pool, false)
    // Keep the pool available if the provider rejects the first connection.
    setData(current => current && { ...current, pools: [pool] })
    return pool.id
  }

  if (!data) return fallback
  return (
    <div className="space-y-4">
      <SettingSection title="Provider accounts">
        {providers.map(provider => {
          const accounts = data.accounts.filter(a => a.engine_family === provider.id)
          const connected = accounts.filter(a => a.status === "healthy").length
          return (
            <Collapsible key={provider.id} className="px-3 sm:px-5">
              <div className="flex items-center gap-3 py-4">
                <span className={`hidden size-9 shrink-0 place-items-center rounded-lg sm:grid ${provider.color}`}>
                  <provider.icon className="size-5" />
                </span>
                <div className="mr-auto flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
                  <h4 className="font-medium">{provider.name}</h4>
                  <Badge variant="secondary" className={connected ? "bg-emerald-500/10 text-emerald-700 dark:text-emerald-400" : "text-muted-foreground"}>
                    <span className={`size-1.5 rounded-full ${connected ? "bg-emerald-500" : "bg-muted-foreground/60"}`} />
                    {accounts.length ? `${connected} connected` : "Not configured"}
                  </Badge>
                </div>
                {accounts.length ? <CollapsibleTrigger asChild>
                  <Button size="sm" variant="outline" className="group">
                    Manage <ChevronDown className="transition-transform group-data-[state=open]:rotate-180" />
                  </Button>
                </CollapsibleTrigger> :
                  <Button size="sm" variant="outline" onClick={() => setConnection({ provider })}>Connect</Button>}
              </div>
              <CollapsibleContent className="divide-y border-t pb-4">
                {accounts.map(account => <AccountRow key={account.id} account={account} refresh={refresh}
                  pool={data.pools.find(p => p.id === account.pool_id)} edit={() => setConnection({ provider, account })} />)}
                <div className="pt-3">
                  <Button size="sm" variant="ghost" onClick={() => setConnection({ provider })}><Plus /> Add account</Button>
                </div>
              </CollapsibleContent>
            </Collapsible>
          )
        })}
      </SettingSection>
      <AccountPools {...data} refresh={refresh} />
      {connection && <ProviderConnect {...connection} pools={data.pools} ensurePool={ensurePool}
        close={() => setConnection(undefined)} saved={() => {
          setConnection(undefined)
          toast.success(connection.account ? "Account updated" : "Account connected")
          refresh()
        }} />}
    </div>
  )
}
