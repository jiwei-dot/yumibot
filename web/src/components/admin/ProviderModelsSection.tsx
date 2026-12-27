import { useState } from "react"
import { Plus, RefreshCw, Trash2 } from "lucide-react"
import type { Engine, ModelOption } from "@/api/types"
import { SettingsGroup, useSearchTarget } from "@/components/settings/SettingsLayout"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Switch } from "@/components/ui/switch"
import { AddCustomModel } from "./AddCustomModel"
import { useProviderModels } from "./useProviderModels"

export interface ModelSettings {
  allowSelection: boolean
  reload: () => Promise<void>
}

interface Props extends ModelSettings {
  engine: Engine
  accountRevision?: number
}

export function ProviderModelsSection({ engine, allowSelection, reload, accountRevision = 0 }: Props) {
  const { catalog, fallback, update, error, saving, refreshModels, refreshing, loading } =
    useProviderModels(engine, reload, accountRevision)
  const models = catalog?.models
  const [query, setQuery] = useState("")
  const [adding, setAdding] = useState(false)
  const ref = useSearchTarget<HTMLElement>("models")
  const term = query.trim().toLowerCase()
  const matches = models?.filter(model => [model.name, model.id].some(text => text.toLowerCase().includes(term))) ?? []
  const hidden = models?.filter(model => model.hidden).length ?? 0
  const hide = matches.some(model => !model.hidden)

  function visibility(targets: ModelOption[], hidden: boolean) {
    const ids = new Set(targets.map(model => model.id))
    void update(rows => rows.map(row => ids.has(row.id) ? { ...row, hidden } : row))
  }

  return (
    <section ref={ref} tabIndex={-1} aria-label="Models" aria-busy={saving || refreshing}
      className="mt-2 space-y-3 border-t border-border/50 pt-4 outline-none">
      <header className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex-[1_1_13rem]">
          <h4 className="font-medium">Models</h4>
          <p className="mt-1 text-xs leading-[18px] text-muted-foreground">Turning a model off hides it from the model picker.</p>
        </div>
        <Button variant="ghost" size="icon-sm" aria-label="Refresh models" title="Refresh models"
          disabled={saving || refreshing || loading} onClick={refreshModels}>
          <RefreshCw className={refreshing ? "size-3.5 animate-spin" : "size-3.5"} />
        </Button>
        <Button size="sm" variant="outline" disabled={!models || adding || saving || refreshing} onClick={() => setAdding(true)}>
          <Plus className="size-3.5" /> Add custom model
        </Button>
      </header>
      {!allowSelection && <p className="text-xs text-muted-foreground">Model selection is currently off in Access.</p>}
      {adding && <AddCustomModel engine={engine} models={models ?? []} close={() => setAdding(false)}
        add={model => update(rows => [...rows, model])} />}
      {!models ? fallback : !catalog.available && models.length === 0 ? (
        <p className="py-2 text-sm text-muted-foreground">Connect an account above to load available models.</p>
      ) : <>
        <div className="grid grid-cols-[1fr_auto] items-center gap-2 @min-[44rem]/providers:grid-cols-[1fr_auto_auto]">
          <Input aria-label="Filter models" placeholder="Filter models" className="col-span-full @min-[44rem]/providers:col-auto"
            value={query} onChange={event => setQuery(event.target.value)} />
          <span className="text-xs whitespace-nowrap text-muted-foreground tabular-nums">
            {models.length} {models.length === 1 ? "model" : "models"}{hidden > 0 && ` · ${hidden} hidden`}
          </span>
          <Button size="sm" variant="ghost" disabled={refreshing || !matches.length} onClick={() => visibility(matches, hide)}>
            {hide ? "Hide" : "Show"} {term ? "matches" : "all"}
          </Button>
        </div>
        <SettingsGroup variant="flat">
          {matches.map(model => (
            <div key={model.id} className="flex min-h-12 items-center gap-2 py-2">
              <div className="min-w-0 flex-1">
                <div className="flex flex-wrap items-baseline gap-x-2">
                  <span className="font-medium wrap-anywhere">{model.name}</span>
                  {[model.fast_mode && "Fast mode", model.custom && "Custom", model.legacy && "Legacy"].map(tag =>
                    tag && <span key={tag} className="text-xs text-muted-foreground">{tag}</span>)}
                </div>
                {model.name !== model.id && <p className="truncate text-xs text-muted-foreground" title={model.id}>{model.id}</p>}
              </div>
              {model.custom && <Button variant="ghost" size="icon-sm" aria-label={`Delete ${model.name}`}
                className="text-muted-foreground hover:text-destructive" disabled={saving || refreshing}
                onClick={() => void update(rows => rows.filter(row => row.id !== model.id))}>
                <Trash2 className="size-3.5" />
              </Button>}
              <Switch disabled={refreshing} aria-label={model.name} checked={!model.hidden}
                onCheckedChange={checked => visibility([model], !checked)} />
            </div>
          ))}
          {!matches.length && <p className="py-2 text-xs text-muted-foreground">{term ? "No matching models." : "No models yet."}</p>}
        </SettingsGroup>
      </>}
      {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
    </section>
  )
}
