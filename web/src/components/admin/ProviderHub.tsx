import { useState } from "react"
import { Pencil, Plus, Trash2 } from "lucide-react"
import { toast } from "sonner"
import { admin } from "@/api/client"
import type { Account, AccountTest, Pool } from "@/api/types"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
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

function StatusDot({ connected }: { connected: boolean }) {
  return <span aria-hidden className={`size-1.5 rounded-full ${connected ? "bg-emerald-500" : "bg-muted-foreground/40"}`} />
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
    <div className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-2 gap-y-1 bg-muted/25 px-4 py-2.5 text-xs text-muted-foreground">
      <div className="col-span-2 flex flex-wrap items-center gap-x-3 gap-y-1 sm:col-span-1">
        <Badge variant="secondary" className="rounded-md px-1.5 py-0 text-[11px]">
          {account.auth_kind === "api_key" ? "API" : "Subscription"}
        </Badge>
        <span className="inline-flex items-center gap-1.5 capitalize">
          <StatusDot connected={account.status === "healthy"} /> {account.status}
        </span>
        <span>Priority <span className="font-mono tabular-nums">{account.priority}</span></span>
        {result?.ok && <Badge role="status" variant="outline" className="bg-card py-0 font-mono text-[11px] tabular-nums">
          OK · {result.latency_ms}ms
        </Badge>}
      </div>
      <p className="wrap-anywhere sm:row-start-2">
        {pool?.name ?? account.pool_id} · <span className="font-mono">{account.id.slice(0, 8)}</span>
      </p>
      <div className="flex items-center gap-0.5 sm:col-start-2 sm:row-span-2 sm:row-start-1">
        <Button variant="ghost" size="xs" disabled={busy} onClick={test}>{busy ? "Testing…" : "Test"}</Button>
        <Button variant="ghost" size="xs" onClick={edit}><Pencil /> Edit</Button>
        <Confirm title="Delete this account?" description="This change is permanent." action="Delete"
          onConfirm={async () => { await admin.remove("accounts", account.id); refresh() }}>
          <Button variant="ghost" size="icon-xs" title="Delete" aria-label="Delete account" className="hover:text-destructive">
            <Trash2 />
          </Button>
        </Confirm>
      </div>
      {result && !result.ok && <p role="alert" className="col-span-2 text-xs text-destructive wrap-anywhere">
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
            <section key={provider.id} className="divide-y">
              <div className="flex items-center gap-3 px-4 py-3">
                <span className="grid size-7 shrink-0 place-items-center rounded-md border bg-muted/50 text-foreground">
                  <provider.icon className="size-4" />
                </span>
                <div className="mr-auto flex min-w-0 flex-col gap-x-3 gap-y-0.5 sm:flex-row sm:flex-wrap sm:items-center">
                  <h3 className="font-medium">{provider.name}</h3>
                  <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground">
                    <StatusDot connected={connected > 0} />
                    {accounts.length ? `${connected} connected` : "Not configured"}
                  </span>
                </div>
                <Button size="sm" variant={accounts.length ? "ghost" : "outline"} onClick={() => setConnection({ provider })}>
                  {accounts.length ? <><Plus className="size-3.5" /> Add</> : "Connect"}
                </Button>
              </div>
              {accounts.map(account => <AccountRow key={account.id} account={account} refresh={refresh}
                pool={data.pools.find(p => p.id === account.pool_id)} edit={() => setConnection({ provider, account })} />)}
            </section>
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
