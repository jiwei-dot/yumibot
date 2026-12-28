import { Check, ChevronDown, Search, Sparkles, Star } from "lucide-react"
import { providerIcons } from "@/components/providers/ProviderIcons"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { cn } from "@/lib/utils"
import type { ModelSelection, PickerModel } from "./useModelSelection"

interface Props {
  selection: ModelSelection
  rows: PickerModel[]
  viewingFavorites: boolean
  query: string
  search: (query: string) => void
  choose: (model?: PickerModel) => void
  expand?: () => void
  manage?: () => void
}

export function ModelPickerList({ selection, rows, viewingFavorites, query, search, choose, expand, manage }: Props) {
  const { selected, favorites, toggleFavorite, models } = selection
  return (
    <div className="flex min-h-40 min-w-0 flex-1 flex-col">
      <div className="sticky top-0 flex items-center gap-2 border-b px-3 py-1">
        <Search className="size-3.5 shrink-0 text-muted-foreground" />
        <Input aria-label="Search models" placeholder="Search models…" value={query} autoComplete="off"
          className="border-0 bg-transparent px-0 shadow-none focus-visible:ring-0 dark:bg-transparent"
          onChange={event => search(event.target.value)} onKeyDown={event => {
            if (event.key !== "Enter" || event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) return
            event.preventDefault()
            const first = rows.find(model => !model.textOnly)
            if (first) choose(first)
          }} />
      </div>
      <div className="min-h-0 flex-1 space-y-0.5 overflow-y-auto p-1.5">
        <Button type="button" variant="ghost" size="sm" aria-pressed={!selected} onClick={() => choose()}
          className="w-full justify-start gap-2 font-normal aria-pressed:bg-accent">
          <Sparkles className="size-3.5" />Auto{!selected && <Check className="ml-auto size-3.5" />}
        </Button>
        {rows.map((model, index) => {
          const Icon = providerIcons[model.engine]
          const active = model.key === selected?.key
          const favorite = favorites.has(model.key)
          return (
            <div key={model.key} className={cn("group flex items-center rounded-lg pr-1 hover:bg-accent/70", active && "bg-accent")}>
              <Button type="button" variant="ghost" size="sm" aria-pressed={active} aria-label={model.name}
                disabled={model.textOnly} title={model.key} className="min-w-0 flex-1 justify-start gap-2 font-normal has-[>svg]:pr-1"
                onClick={() => choose(model)}>
                <Icon className="size-3.5" />
                <span className="truncate">{model.name}</span>
                {active && <Check className="size-3.5" />}
                {model.textOnly && <span className="ml-auto text-xs text-muted-foreground">Text only</span>}
                {!model.textOnly && index < 9 && <kbd aria-hidden className="ml-auto hidden font-sans text-[10px] text-muted-foreground sm:block">Ctrl+{index + 1}</kbd>}
              </Button>
              <Button type="button" size="icon-xs" variant="ghost" aria-label={`Favorite ${model.name}`}
                aria-pressed={favorite} onClick={() => toggleFavorite(model.key)}
                className={cn("text-muted-foreground", !favorite && "pointer-fine:opacity-0 group-focus-within:opacity-100 group-hover:opacity-100")}>
                <Star className={cn("size-3.5", favorite && "fill-current")} />
              </Button>
            </div>
          )
        })}
        {expand && <Button type="button" variant="ghost" size="sm" onClick={expand}
          className="w-full text-xs text-muted-foreground"><ChevronDown className="size-3" />Show more</Button>}
        {!models.length ? (
          <div className="space-y-2 px-2 py-5 text-center text-xs text-muted-foreground">
            <p>No providers connected yet.</p>
            {manage && <Button type="button" variant="outline" size="sm" onClick={manage}>Open Providers</Button>}
          </div>
        ) : !rows.length && !expand && (
          <p className="p-4 text-center text-xs text-muted-foreground">
            {query.trim() ? "No matching models." : viewingFavorites ? "No favorites yet." : "No models enabled."}
          </p>
        )}
      </div>
    </div>
  )
}
