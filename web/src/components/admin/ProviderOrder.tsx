import { ArrowDown, ArrowUp, Plus, X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { providerIcons } from "./ProviderIcons"
import { providers } from "./providers"

// Only engines registered by the runtime are eligible for Auto.
const supported = providers.filter(provider => provider.engine !== "antigravity")

export function ProviderOrder({ order, change }: {
  order: string[]
  change: (order: string[]) => void
}) {
  const available = supported.filter(p => !order.includes(p.engine))

  function move(index: number, offset: number) {
    const next = [...order]
    next.splice(index + offset, 0, ...next.splice(index, 1))
    change(next)
  }

  return (
    <div className="w-72 max-w-full">
      <ol aria-label="Auto provider order" className="space-y-1">
        {order.map((id, index) => {
          const provider = supported.find(p => p.engine === id)
          const Icon = provider && providerIcons[provider.engine]
          const name = provider?.name ?? "Unsupported provider"
          return (
            <li key={id} className="flex items-center gap-1">
              <span className="me-auto flex items-center gap-2 text-sm">
                <span className="text-xs text-muted-foreground tabular-nums">{index + 1}</span>
                {Icon && <Icon className="size-4" />}{name}
              </span>
              <Button type="button" variant="ghost" size="icon-sm" aria-label={`Move ${name} up`}
                disabled={index === 0} onClick={() => move(index, -1)}><ArrowUp /></Button>
              <Button type="button" variant="ghost" size="icon-sm" aria-label={`Move ${name} down`}
                disabled={index === order.length - 1} onClick={() => move(index, 1)}><ArrowDown /></Button>
              <Button type="button" variant="ghost" size="icon-sm" aria-label={`Remove ${name}`}
                disabled={order.length === 1} onClick={() => change(order.filter(engine => engine !== id))}><X /></Button>
            </li>
          )
        })}
      </ol>
      {!!available.length && <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button type="button" variant="ghost" className="mt-1 text-muted-foreground">
            <Plus /> Add provider
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="start">
          {available.map(p => <DropdownMenuItem key={p.engine} onSelect={() => change([...order, p.engine])}>
            {p.name}
          </DropdownMenuItem>)}
        </DropdownMenuContent>
      </DropdownMenu>}
    </div>
  )
}
