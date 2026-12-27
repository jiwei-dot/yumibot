import { Bot, Check, ChevronRight, CircleAlert, LoaderCircle } from "lucide-react"
import type { Turn } from "@/api/types"
import { providerIcons } from "@/components/providers/ProviderIcons"
import { providerFor } from "@/components/providers/providers"
import { traceButton } from "./WorkEntry"

export function subagentInfo(turn: Turn) {
  const provider = turn.engine ? providerFor(turn.engine) : undefined
  const ProviderIcon = provider ? providerIcons[provider.engine] : Bot
  const title = turn.title || turn.role || provider?.name || "Subagent"
  return { provider, ProviderIcon, title }
}

interface Props {
  turn: Turn
  onSelectSubagent: (turnId: string) => void
}

export function SubagentRow({ turn, onSelectSubagent }: Props) {
  const { provider, ProviderIcon, title } = subagentInfo(turn)
  const model = turn.model || provider?.name
  const { status } = turn
  return (
    <li data-slot="trace-step">
      <button type="button" id={`subagent-${turn.turn_id}`} className={traceButton} aria-haspopup="dialog"
        onClick={() => onSelectSubagent(turn.turn_id)}>
        {status === "failed" ? <CircleAlert className="size-3.5 shrink-0 text-destructive" /> :
          <ProviderIcon className="size-3.5 shrink-0" />}
        <span className="min-w-0 flex-1 truncate font-medium text-foreground/90">{title}</span>
        {model && model !== title && (
          <span className="hidden max-w-[40%] shrink-0 rounded-md bg-muted/60 px-1.5 py-0.5 text-[11px] font-normal text-muted-foreground sm:inline-flex">
            <span className="truncate">{model}</span>
          </span>
        )}
        {status === "succeeded" ? <Check className="size-3.5 shrink-0 text-muted-foreground" aria-label="Completed" /> :
          status === "failed" ? <span className="shrink-0 text-xs text-destructive">Failed</span> :
          status === "canceled" ? <span className="shrink-0 text-xs text-muted-foreground">Stopped</span> :
          <LoaderCircle className="size-3.5 shrink-0 animate-spin text-muted-foreground" aria-label="Running" />}
        <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" />
      </button>
    </li>
  )
}
