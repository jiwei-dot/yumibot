import { Plus, Star } from "lucide-react"
import type { Engine, ProviderCatalog } from "@/api/types"
import { providerIcons } from "@/components/providers/ProviderIcons"
import { providerFor } from "@/components/providers/providers"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"

export type Source = Engine | "favorites"

interface Props {
  providers: (ProviderCatalog & { textOnly?: boolean })[]
  active?: Source
  select: (source: Source) => void
  manage?: () => void
}

export function ModelPickerRail({ providers, active, select, manage }: Props) {
  const sources = [
    { id: "favorites" as const, textOnly: false, name: "Favorites", Icon: Star },
    ...providers.map(({ engine, name, textOnly }) => ({
      id: engine, textOnly, name: providerFor(engine)?.name ?? name, Icon: providerIcons[engine],
    })),
  ]
  return (
    <nav aria-label="Model providers"
      className="flex shrink-0 items-center gap-1 overflow-x-auto overflow-y-hidden border-b bg-muted/40 p-1.5 sm:w-11 sm:flex-col sm:overflow-x-hidden sm:overflow-y-auto sm:border-r sm:border-b-0">
      {sources.map(({ id, name, Icon, textOnly }) => (
        <Button key={id} type="button" variant="ghost" size="icon-sm" aria-label={name} title={textOnly ? `${name} · Text only` : name}
          aria-pressed={id === active} onClick={() => select(id)}
          className={cn("relative text-muted-foreground", textOnly && "opacity-60", id === active && "bg-accent text-foreground")}>
          {id === active && <span className="absolute bottom-0 h-0.5 w-4 rounded-full bg-primary sm:top-2 sm:bottom-auto sm:left-0 sm:h-4 sm:w-0.5" />}
          <Icon className="size-4" />
        </Button>
      ))}
      {manage && <Button type="button" size="icon-sm" variant="ghost" aria-label="Manage providers" title="Open Providers"
        className="ml-auto text-muted-foreground sm:mt-auto sm:ml-0" onClick={manage}><Plus /></Button>}
    </nav>
  )
}
