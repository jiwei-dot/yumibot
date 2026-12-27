import { useRef, useState } from "react"
import { admin } from "@/api/client"
import type { Pool } from "@/api/types"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"
import { ProviderDetail } from "./ProviderDetail"
import { providerIcons } from "./ProviderIcons"
import { providers } from "./providers"
import { useSettings } from "./useSettings"

async function inventory() {
  const [pools, accounts] = await Promise.all([admin.pools(), admin.accounts()])
  return { pools: pools ?? [], accounts: accounts ?? [] }
}

export function ProviderHub() {
  const { data, setData, refresh, fallback } = useSettings(inventory)
  const [selected, setSelected] = useState(providers[0])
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
    <div className="flex flex-col gap-6 md:flex-row lg:gap-8">
      <nav aria-label="Providers" className="shrink-0 space-y-1 md:w-52">
        {providers.map(provider => {
          const Icon = providerIcons[provider.engine]
          const count = data.accounts.filter(a => a.engine_family === provider.engine && a.status === "healthy").length
          const active = selected === provider
          return (
            <Button key={provider.engine} variant="ghost" aria-current={active ? "true" : undefined}
              onClick={() => setSelected(provider)}
              className={cn("h-auto w-full justify-start rounded-lg px-2.5 py-2 text-left",
                active ? "bg-foreground/[0.08] hover:bg-foreground/[0.08] dark:hover:bg-foreground/[0.08]"
                  : "hover:bg-foreground/[0.04] dark:hover:bg-foreground/[0.04]")}>
              <span className="grid w-7 shrink-0 place-items-center"><Icon className="size-5" /></span>
              <span className="flex min-w-0 flex-1 flex-col">
                {provider.name}
                {provider.subtitle && <span className="text-xs font-normal text-muted-foreground">{provider.subtitle}</span>}
              </span>
              <span className="flex items-center gap-1.5 text-xs font-normal text-muted-foreground tabular-nums">
                <span className={cn("size-1.5 rounded-full", count ? "bg-emerald-500" : "bg-muted-foreground/40")} />
                {count}<span className="sr-only"> connected</span>
              </span>
            </Button>
          )
        })}
      </nav>
      <ProviderDetail key={selected.engine} provider={selected} {...data} ensurePool={ensurePool} refresh={refresh} />
    </div>
  )
}
