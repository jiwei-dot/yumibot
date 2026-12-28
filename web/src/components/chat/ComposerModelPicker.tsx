import { useRef, useState } from "react"
import { Sparkles } from "lucide-react"
import { providerIcons } from "@/components/providers/ProviderIcons"
import { Button } from "@/components/ui/button"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { ModelEffortColumn, effortLabel } from "./ModelEffortColumn"
import { ModelPickerList } from "./ModelPickerList"
import { ModelPickerRail, type Source } from "./ModelPickerRail"
import type { ModelSelection, PickerModel } from "./useModelSelection"

interface Props {
  selection: ModelSelection
  openProviders?: (trigger: HTMLElement) => void
}

export function ComposerModelPicker({ selection, openProviders }: Props) {
  const { providers, selected, effort, models, favorites } = selection
  const trigger = useRef<HTMLButtonElement>(null)
  const [open, setOpen] = useState(false)
  const [source, setSource] = useState<Source>()
  const [query, setQuery] = useState("")
  const [expanded, setExpanded] = useState(false)
  const Icon = selected ? providerIcons[selected.engine] : Sparkles
  const term = query.trim().toLowerCase()
  const active = source === "favorites" || providers.some(p => p.engine === source)
    ? source : selected?.engine ?? models.find(model => !model.textOnly)?.engine ?? models[0]?.engine ?? providers[0]?.engine
  const matches = models.filter(model => {
    if (term) return [model.name, model.key].some(text => text.toLowerCase().includes(term))
    return active === "favorites" ? favorites.has(model.key) : model.engine === active
  })
  const rows = matches.filter(model => term || expanded || !model.legacy || model.key === selected?.key)

  function selectSource(next?: Source) {
    setSource(next)
    setQuery("")
    setExpanded(false)
  }

  function choose(model?: PickerModel) {
    if (model?.textOnly) return
    selection.choose(model)
    if (!model?.efforts?.length) setOpen(false)
  }

  const manage = openProviders && (() => {
    setOpen(false)
    openProviders(trigger.current!)
  })

  return (
    <Popover open={open} onOpenChange={next => {
      if (next) selectSource(selected?.engine)
      setOpen(next)
    }}>
      <PopoverTrigger asChild>
        <Button ref={trigger} type="button" variant="ghost" size="sm" aria-label="Model"
          className="h-7 min-w-0 max-w-[65%] gap-1.5 rounded-lg px-2.5 text-xs sm:h-7">
          <Icon className="size-3.5 text-muted-foreground" />
          <span className="truncate">{selected?.name ?? "Auto"}</span>
          {effort && <span className="font-normal text-muted-foreground">{effortLabel(effort)}</span>}
        </Button>
      </PopoverTrigger>
      <PopoverContent side="top" align="start" sideOffset={8} collisionPadding={10} aria-label="Choose model"
        className="flex max-h-[min(26rem,var(--radix-popover-content-available-height))] w-[min(552px,calc(100vw-20px))] flex-col overflow-y-auto rounded-xl p-0 shadow-lg sm:flex-row"
        onOpenAutoFocus={event => {
          event.preventDefault()
          const content = event.target as HTMLElement
          if (matchMedia("(pointer: coarse)").matches) content.focus()
          else content.querySelector("input")?.focus()
        }}
        onKeyDown={event => {
          if (!event.ctrlKey || event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229 || !/^[1-9]$/.test(event.key)) return
          const model = rows[Number(event.key) - 1]
          if (model) {
            event.preventDefault()
            choose(model)
          }
        }}>
        <ModelPickerRail providers={providers} active={term ? undefined : active} select={selectSource} manage={manage} />
        <ModelPickerList selection={selection} rows={rows} viewingFavorites={active === "favorites"}
          query={query} search={setQuery} choose={choose} manage={manage}
          expand={matches.length > rows.length ? () => setExpanded(true) : undefined} />
        {!!selected?.efforts?.length && <ModelEffortColumn model={selected} effort={effort}
          select={value => { selection.chooseEffort(value); setOpen(false) }} />}
      </PopoverContent>
    </Popover>
  )
}
