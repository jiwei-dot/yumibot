import { useEffect, useState } from "react"
import { ChevronDown, ChevronRight } from "lucide-react"
import { active } from "@/api/events"
import type { ProjectedEvent, Turn } from "@/api/types"
import { Trace, TraceContent, TraceTrigger } from "@/components/ui/trace"
import type { TurnView, WorkItem } from "./deriveTurnView"
import { SubagentRow } from "./SubagentRow"
import { Activity, delegationTool, WorkEntry } from "./WorkEntry"

export function seconds(start: number, end: number) {
  return Math.floor(Math.max(0, end - start) / 1000)
}

export function Elapsed({ start, label = "Working" }: { start: number; label?: string }) {
  const [mountedAt] = useState(Date.now)
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [])
  return <span className="tabular-nums">{label} for {seconds(Number.isFinite(start) ? start : mountedAt, now)}s</span>
}

function isDelegation(item: WorkItem) {
  const tool = delegationTool(item)
  return tool ? tool === "delegate_task" : item.kind === "delegation"
}

function timeline({ workItems, subagents }: TurnView, events: ProjectedEvent[] = []) {
  if (!subagents.length) return workItems
  const ordered = subagents.every(turn => turn.created_at)
    ? subagents.toSorted((a, b) => Date.parse(a.created_at!) - Date.parse(b.created_at!))
    : subagents
  const remaining = new Map(ordered.map(turn => [turn.turn_id, turn]))
  const matches = new Map<WorkItem, Turn>()
  const calls = workItems.filter(isDelegation)
  // Reserve exact matches before pairing local CLI call IDs by phase and FIFO.
  for (const item of calls) {
    const child = remaining.get(item.id ?? "") ?? remaining.get(item.target ?? "")
    if (child) {
      matches.set(item, child)
      remaining.delete(child.turn_id)
    }
  }
  for (const item of calls) {
    if (matches.has(item) || !remaining.size) continue
    const children = [...remaining.values()]
    const phase = item.phase
    const child = (phase && children.find(turn => active(turn.status) === active(phase))) || children[0]
    matches.set(item, child)
    remaining.delete(child.turn_id)
  }
  const steps: (Turn | WorkItem)[] = []
  for (const item of workItems) {
    const child = matches.get(item)
    if (child) steps.push(child)
    else if (!delegationTool(item)) steps.push(item)
  }
  // Some providers emit child turns without a corresponding tool call.
  if (remaining.size) {
    const times = new Map(events.map(event => [event.sequence, Date.parse(event.time ?? "")]))
    for (const child of remaining.values()) {
      const start = Date.parse(child.created_at ?? "")
      const index = steps.findIndex(step => start < ("turn_id" in step
        ? Date.parse(step.created_at ?? "") : times.get(step.sequence) ?? NaN))
      steps.splice(index < 0 ? steps.length : index, 0, child)
    }
  }
  return steps
}

interface Props {
  view: TurnView
  events?: ProjectedEvent[]
  onSelectSubagent: (turnId: string) => void
  inspecting?: boolean
  inline?: boolean
}

function WorkLog({ view, events, onSelectSubagent, inspecting, inline }: Props) {
  const [open, setOpen] = useState(!!inline || !!inspecting)
  const { live, subagents, currentActivity, startedAt, finishedAt } = view
  const rows = timeline(view, events).map(step => "turn_id" in step
    ? <SubagentRow key={`child-${step.turn_id}`} turn={step} onSelectSubagent={onSelectSubagent} />
    : <WorkEntry key={step.sequence} item={step} />)
  const start = Date.parse(startedAt ?? "")
  const end = Date.parse(finishedAt ?? "")
  const duration = end >= start ? `Worked for ${seconds(start, end)}s · ` : ""
  const label = inline ? "Steps" : live ? <Elapsed start={start} /> :
    `${duration}${rows.length} ${rows.length === 1 ? "step" : "steps"}`
  const Chevron = open ? ChevronDown : ChevronRight
  const hideActivity = currentActivity && subagents.length > 0 && delegationTool(currentActivity)
  return (
    <Trace data-slot="trace" open={open} onOpenChange={setOpen} className="text-sm text-muted-foreground tabular-nums">
      {rows.length ? (
        <TraceTrigger data-slot="trace-trigger" className="flex max-w-full items-center gap-1 rounded hover:text-foreground">
          {label}<Chevron className="size-3.5 shrink-0" />
        </TraceTrigger>
      ) : label}
      {!open && currentActivity && !hideActivity && <Activity item={currentActivity} />}
      <TraceContent data-slot="trace-content">
        <ol className="pt-1.5">{rows}</ol>
      </TraceContent>
    </Trace>
  )
}

export function AgentTrace({ details, ...props }: Props & { details: boolean }) {
  const { view, inline } = props
  if (!details) {
    return view.live && !view.answer.trim()
      ? <p role="status" className="shimmer w-fit max-w-full truncate text-sm">Working…</p> : null
  }
  if ((!view.live || inline) && !view.workItems.length && !view.subagents.length) return null
  // Reset completed root traces, keeping the inspector's focus target available.
  return <WorkLog key={inline ? "steps" : view.live ? "live" : "finished"} {...props} />
}
