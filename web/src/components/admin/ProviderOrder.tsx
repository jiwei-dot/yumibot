import { ArrowDown, ArrowUp } from "lucide-react"
import type { Engine } from "@/api/types"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"
import { providerIcons } from "@/components/providers/ProviderIcons"
import type { Provider } from "@/components/providers/providers"

export function ProviderOrder({ order, connected, change }: {
  order: Provider[]
  connected: Set<Engine>
  change: (order: Provider[]) => void
}) {
  function move(index: number, offset: number) {
    const next = [...order]
    next.splice(index + offset, 0, ...next.splice(index, 1))
    change(next)
  }

  return (
    <ol aria-label="Auto provider order" className="divide-y divide-border/50">
      {order.map(({ engine, name }, index) => {
        const Icon = providerIcons[engine]
        const available = connected.has(engine)
        const status = available ? "Connected" : "Not connected"
        return (
          <li key={engine} className="flex items-center gap-1 px-3 py-2 sm:px-4">
            <span className="me-auto flex items-center gap-2 text-sm">
              <span className="w-4 text-xs text-muted-foreground tabular-nums">{index + 1}</span>
              <Icon className="size-4" />{name}
              <span role="img" aria-label={status} title={status}
                className={cn("size-1.5 rounded-full", available ? "bg-emerald-500" : "bg-muted-foreground/40")} />
            </span>
            <Button type="button" variant="ghost" size="icon-sm" aria-label={`Move ${name} up`}
              disabled={index === 0} onClick={() => move(index, -1)}><ArrowUp /></Button>
            <Button type="button" variant="ghost" size="icon-sm" aria-label={`Move ${name} down`}
              disabled={index === order.length - 1} onClick={() => move(index, 1)}><ArrowDown /></Button>
          </li>
        )
      })}
    </ol>
  )
}
