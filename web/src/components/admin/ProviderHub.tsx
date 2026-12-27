import { useContext, useEffect, useRef, useState } from "react"
import { admin } from "@/api/client"
import type { Account, Pool } from "@/api/types"
import { Button } from "@/components/ui/button"
import { cn, reportError } from "@/lib/utils"
import { SearchDestination, SettingsGroup, SettingsSection, useSearchTarget } from "@/components/settings/SettingsLayout"
import { AccountPools } from "./AccountPools"
import { AutoRoutingSection } from "./AutoRoutingSection"
import type { ModelSettings } from "./ProviderModelsSection"
import { ProviderDetail } from "./ProviderDetail"
import { providerIcons } from "@/components/providers/ProviderIcons"
import { providerFor, providers, type Provider } from "@/components/providers/providers"
import { useSettings } from "./useSettings"

async function inventory() {
  const [pools, accounts] = await Promise.all([admin.pools(), admin.accounts()])
  return {
    pools: pools ?? [],
    accounts: (accounts ?? []).map(account => ({
      ...account, engine_family: providerFor(account.engine_family)?.engine ?? account.engine_family,
    })),
  }
}

function ProviderButton({ provider, accounts, active, select }: {
  provider: Provider
  accounts: Account[]
  active: boolean
  select: () => void
}) {
  const ref = useSearchTarget<HTMLButtonElement>(provider.engine)
  const Icon = providerIcons[provider.engine]
  const rows = accounts.filter(a => a.engine_family === provider.engine)
  const count = rows.filter(a => a.status === "healthy").length
  const warning = rows.some(a => a.status === "unhealthy")
  const summary = warning ? "Needs attention" : count ? `${count} connected` : "Not connected"
  return (
    <Button ref={ref} variant="ghost" aria-current={active ? "true" : undefined} onClick={select}
      className={cn("h-auto justify-start gap-2.5 py-2.5 text-left has-[>svg]:px-2 sm:h-auto @min-[48rem]/providers:w-full",
        active && "bg-sidebar-row-selected hover:bg-sidebar-row-selected dark:hover:bg-sidebar-row-selected")}>
      <span className="grid size-8 shrink-0 place-items-center"><Icon className="size-5" /></span>
      <span className="flex flex-col">
        {provider.name}
        {provider.subtitle && <span className="text-xs leading-[18px] font-normal text-muted-foreground">{provider.subtitle}</span>}
        <span className="flex items-center gap-1.5 text-xs leading-[18px] font-normal text-muted-foreground tabular-nums">
          <span className={cn("size-1.5 rounded-full", warning ? "bg-amber-500" : count ? "bg-emerald-500" : "bg-muted-foreground/40")} />
          {summary}
        </span>
      </span>
    </Button>
  )
}

export function ProviderHub({ allowSelection, reload }: ModelSettings) {
  const { data, setData, refresh, fallback } = useSettings(inventory)
  const [selected, setSelected] = useState(providers[0])
  const destination = useContext(SearchDestination)
  useEffect(() => {
    const match = providers.find(provider => provider.engine === destination.target?.split(":")[0])
    if (match) setSelected(match)
  }, [destination])
  const creating = useRef<Promise<string> | null>(null)

  async function createPool() {
    const pool: Pool = { id: crypto.randomUUID(), name: "Default" }
    await admin.savePool(pool, false)
    setData(current => current && { ...current, pools: [...current.pools, pool] })
    return pool.id
  }

  if (!data) return fallback
  const defaultPool = data.pools.find(p => p.name === "Default") ?? data.pools[0]
  async function ensurePool(id?: string) {
    if (id) return id
    if (defaultPool) return defaultPool.id
    // Switching providers during the first request must not create another pool.
    creating.current ??= createPool().finally(() => { creating.current = null })
    return creating.current
  }

  return (
    <>
      <SettingsSection title="Providers" description="Yumi uses available subscriptions first, then API keys.">
        <SettingsGroup className="@container/providers">
          <div className="@min-[48rem]/providers:grid @min-[48rem]/providers:grid-cols-[15rem_minmax(0,1fr)]">
            <nav aria-label="Providers" className="flex gap-1 overflow-x-auto border-b border-border/60 p-2 @min-[48rem]/providers:flex-col @min-[48rem]/providers:border-r @min-[48rem]/providers:border-b-0">
              {providers.map(provider => <ProviderButton key={provider.engine} provider={provider} accounts={data.accounts}
                active={selected === provider} select={() => setSelected(provider)} />)}
            </nav>
            <ProviderDetail key={selected.engine} provider={selected} {...data} ensurePool={ensurePool}
              allowSelection={allowSelection} reload={reload} refresh={() => {
                refresh()
                void reload().catch(reportError)
              }} />
          </div>
        </SettingsGroup>
      </SettingsSection>
      <AutoRoutingSection accounts={data.accounts} />
      <AccountPools {...data} refresh={refresh} />
    </>
  )
}
