import { active } from "@/api/events"
import type { Turn } from "@/api/types"
import { Badge } from "@/components/ui/badge"
import { Trace, TraceContent, TraceIcon, TraceStep, TraceTrigger } from "@/components/ui/trace"

const labels = {
  pending: "Waiting…", running: "Working…", succeeded: "Completed", failed: "Failed", canceled: "Stopped",
}

export function AgentTrace({ turn, details }: { turn: Turn; details: boolean }) {
  const live = active(turn.status)
  const events = turn.events ?? []
  if (!details) {
    return live ? <p role="status" className="shimmer w-fit max-w-full truncate text-sm">Working…</p> : null
  }

  const steps = events.filter(e => ["progress", "status", "detail"].includes(e.kind))
  const summary = live && steps.findLast(e => e.kind === "progress")?.text
  const model = [turn.engine, turn.model].filter(Boolean).join(" · ")
  return (
    <Trace defaultOpen={live}>
      <TraceTrigger>
        <TraceIcon status={turn.status} />
        <span className={live ? "shimmer truncate" : "truncate"}>{summary || labels[turn.status]}</span>
        {model && <Badge variant="secondary" className="max-w-40 truncate">{model}</Badge>}
      </TraceTrigger>
      <TraceContent>
        <ol>
          {steps.map((step, index) => {
            const state = index === steps.length - 1 ? turn.status : "succeeded"
            return (
              <TraceStep key={step.sequence} status={step.status && !active(step.status) ? step.status : state}>
                {step.text || labels[step.status ?? state]}
              </TraceStep>
            )
          })}
          {!steps.length && <TraceStep status={turn.status}>{labels[turn.status]}</TraceStep>}
        </ol>
      </TraceContent>
    </Trace>
  )
}
