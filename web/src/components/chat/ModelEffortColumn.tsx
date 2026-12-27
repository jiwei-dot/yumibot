import { Check } from "lucide-react"
import { Button } from "@/components/ui/button"
import type { ModelOption } from "@/api/types"

export function effortLabel(value: string) {
  return value === "xhigh" ? "Extra" : value.charAt(0).toUpperCase() + value.slice(1)
}

interface Props {
  model: ModelOption
  effort?: string
  select: (value: string) => void
}

export function ModelEffortColumn({ model, effort, select }: Props) {
  return (
    <section aria-label="Thinking Level" className="shrink-0 overflow-y-auto border-t p-1.5 sm:w-48 sm:border-t-0 sm:border-l">
      <header className="flex items-baseline gap-2 px-2 py-1.5 sm:block sm:py-2">
        <h3 className="shrink-0 text-xs font-medium">Thinking Level</h3>
        <p className="truncate text-xs text-muted-foreground" title={model.name}>{model.name}</p>
      </header>
      <div className="grid grid-cols-2 gap-0.5 sm:grid-cols-1">
        {model.efforts?.map(value => (
          <Button key={value} type="button" variant="ghost" size="sm" aria-pressed={value === effort}
            className="justify-between font-normal aria-pressed:bg-accent" onClick={() => select(value)}>
            {effortLabel(value)}{value === effort && <Check className="size-3.5" />}
          </Button>
        ))}
      </div>
    </section>
  )
}
