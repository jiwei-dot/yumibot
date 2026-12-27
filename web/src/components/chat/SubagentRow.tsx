import { Bot, CircleAlert } from "lucide-react"
import type { Turn } from "@/api/types"
import type { WorkItem } from "./deriveTurnView"

const labels = { pending: "Pending", running: "Running", succeeded: "Finished", failed: "Failed", canceled: "Stopped" }

export function SubagentRow({ turn, item }: { turn?: Turn; item?: WorkItem }) {
  const status = turn?.status ?? item?.phase
  const answer = turn?.events?.filter(event => event.kind === "answer").map(event => event.text).join("").trim()
  const summary = turn?.error?.message || answer || item?.name || turn?.prompt || item?.text
  return (
    <li data-slot="trace-step" className="flex min-h-6 items-center gap-2">
      {status === "failed" ? <CircleAlert className="size-3.5 shrink-0 text-destructive" /> :
        <Bot className="size-3.5 shrink-0" />}
      <span className="shrink-0">Subagent{status && ` · ${labels[status]}`}</span>
      {summary && <span className="truncate" title={summary}>{summary}</span>}
    </li>
  )
}
