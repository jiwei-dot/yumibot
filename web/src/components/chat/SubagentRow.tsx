import { Bot, CircleAlert } from "lucide-react"
import type { Turn } from "@/api/types"
import { providerIcons } from "@/components/providers/ProviderIcons"
import { providerFor } from "@/components/providers/providers"
import { CollapsibleContent } from "@/components/ui/collapsible"
import { deriveTurnView, type WorkItem } from "./deriveTurnView"
import { delegationLabel, describe, TraceStep } from "./WorkEntry"

const labels = { pending: "Pending", running: "Running", succeeded: "Finished", failed: "Failed", canceled: "Stopped" }

export function SubagentRow({ turn, item }: { turn?: Turn; item?: WorkItem }) {
  const view = turn && deriveTurnView(turn, true)
  const phase = turn?.status ?? item?.phase
  const status = phase && labels[phase]
  const provider = turn?.engine && Object.hasOwn(providerIcons, turn.engine) ? providerFor(turn.engine) : undefined
  const ProviderIcon = provider ? providerIcons[provider.engine] : Bot
  const model = turn?.model || provider?.name || "Subagent"
  const summary = [turn?.title || turn?.role, view?.error || view?.answer.trim()].filter(Boolean).join(" · ")
    || turn?.prompt || (item && delegationLabel(item))
  const expandable = view?.answer || view?.error || turn?.prompt || view?.workItems.length
  const metadata = [provider?.name, turn?.model, turn?.effort, turn?.role, status].filter(Boolean).join(" · ")
  const row = <>
    {phase === "failed" ? <CircleAlert className="size-3.5 shrink-0 text-destructive" /> :
      <ProviderIcon className="size-3.5 shrink-0" />}
    <span className="min-w-0 max-w-[45%] truncate font-medium">
      {model}{turn?.effort && <span className="text-xs font-normal"> · {turn.effort}</span>}
    </span>
    {status && <span className="shrink-0">{status}</span>}
    <span className="min-w-0 flex-1 truncate">{summary}</span>
  </>
  return (
    <TraceStep row={row}>
      {!!expandable && <CollapsibleContent className="py-1.5 pl-5.5 space-y-1.5">
        <p className="text-xs wrap-anywhere">{metadata}</p>
        {turn?.title && <p className="font-medium wrap-anywhere">{turn.title}</p>}
        {turn?.prompt && <p className="whitespace-pre-wrap wrap-anywhere">{turn.prompt}</p>}
        {view?.workItems.map(work => (
          <p key={work.sequence} className="text-xs whitespace-pre-wrap wrap-anywhere">{describe(work).label}</p>
        ))}
        {view?.answer && <p className="whitespace-pre-wrap wrap-anywhere text-foreground">{view.answer}</p>}
        {view?.error && <p className="whitespace-pre-wrap wrap-anywhere text-destructive">{view.error}</p>}
      </CollapsibleContent>}
    </TraceStep>
  )
}
