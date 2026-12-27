import { useState } from "react"
import { KeyRound, Link2 } from "lucide-react"
import { toast } from "sonner"
import { admin } from "@/api/client"
import type { Account, Pool } from "@/api/types"
import { Button } from "@/components/ui/button"
import { AccountPools } from "./AccountPools"
import { ProviderConnect, type Connection } from "./ProviderConnect"
import { providers } from "./providers"
import { useSettings } from "./useSettings"

async function inventory() {
  const [pools, accounts] = await Promise.all([admin.pools(), admin.accounts()])
  return { pools, accounts }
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

  function edit(account: Account) {
    const provider = providers.find(item => item.id === account.engine_family)
    if (provider) setConnection({ provider, kind: account.auth_kind, account })
  }

  if (!data) return fallback
  return (
    <div className="space-y-7">
      <section className="space-y-4">
        <header>
          <h3 className="text-base font-semibold tracking-tight">Connect a provider</h3>
          <p className="text-muted-foreground">Healthy subscriptions are used first. API keys cover the rest.</p>
        </header>
        <div className="grid gap-3 sm:grid-cols-2">
          {providers.map(provider => {
            const count = data.accounts.filter(a => a.engine_family === provider.id).length
            return (
              <article key={provider.id} className="space-y-4 rounded-xl border bg-card p-4 shadow-xs">
                <div className="flex items-center gap-3">
                  <span className={`grid size-10 place-items-center rounded-xl ${provider.color}`}>
                    <provider.icon className="size-6" />
                  </span>
                  <div>
                    <h4 className="font-semibold">{provider.name}</h4>
                    <p className="text-xs text-muted-foreground">{count ? `${count} account${count === 1 ? "" : "s"}` : "No accounts"}</p>
                  </div>
                </div>
                <div className="grid grid-cols-2 gap-2">
                  <Button size="sm" variant="outline" onClick={() => setConnection({ provider, kind: "api_key" })}>
                    <KeyRound /> API Key
                  </Button>
                  <Button size="sm" variant="secondary" onClick={() => setConnection({ provider, kind: "oauth_subscription" })}>
                    <Link2 /> Subscription
                  </Button>
                </div>
              </article>
            )
          })}
        </div>
      </section>
      <AccountPools {...data} refresh={refresh} edit={edit} />
      {connection && <ProviderConnect {...connection} pools={data.pools} ensurePool={ensurePool}
        close={() => setConnection(undefined)} saved={() => {
          setConnection(undefined)
          toast.success(connection.account ? "Account updated" : "Account connected")
          refresh()
        }} />}
    </div>
  )
}
