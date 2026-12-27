import { useEffect, useState } from "react"
import { ChevronDown, ChevronRight } from "lucide-react"
import { Trace, TraceContent, TraceTrigger } from "@/components/ui/trace"
import type { TurnView } from "./deriveTurnView"
import { SubagentRow } from "./SubagentRow"
import { Activity, WorkEntry } from "./WorkEntry"

function seconds(start: number, end: number) {
  return Math.floor(Math.max(0, end - start) / 1000)
}

function Elapsed({ start }: { start: number }) {
  const [now, setNow] = useState(Date.now)
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(timer)
  }, [])
  return <span className="tabular-nums">Working for {seconds(start, now)}s</span>
}

function WorkLog({ view }: { view: TurnView }) {
  const [open, setOpen] = useState(false)
  const [mountedAt] = useState(Date.now)
  const { live, workItems, subagents, currentActivity, startedAt, finishedAt } = view
  const remaining = new Map(subagents.map(turn => [turn.turn_id, turn]))
  const rows = workItems.map(item => {
    if (item.kind === "delegation") {
      const child = remaining.get(item.id ?? "") ?? remaining.get(item.target ?? "")
      if (child) {
        remaining.delete(child.turn_id)
        return <SubagentRow key={item.sequence} item={item} turn={child} />
      }
    }
    return <WorkEntry key={item.sequence} item={item} />
  })
  for (const child of remaining.values()) rows.push(<SubagentRow key={`child-${child.turn_id}`} turn={child} />)
  const start = Date.parse(startedAt ?? "")
  const end = Date.parse(finishedAt ?? "")
  const duration = end >= start ? `Worked for ${seconds(start, end)}s · ` : ""
  const label = live ? <Elapsed start={Number.isFinite(start) ? start : mountedAt} /> :
    `${duration}${rows.length} ${rows.length === 1 ? "step" : "steps"}`
  const Chevron = open ? ChevronDown : ChevronRight
  return (
    <Trace data-slot="trace" open={open} onOpenChange={setOpen} className="text-sm text-muted-foreground tabular-nums">
      {rows.length ? (
        <TraceTrigger data-slot="trace-trigger" className="flex max-w-full items-center gap-1 rounded hover:text-foreground">
          {label}<Chevron className="size-3.5 shrink-0" />
        </TraceTrigger>
      ) : label}
      {!open && currentActivity && <Activity item={currentActivity} />}
      <TraceContent data-slot="trace-content">
        <ol className="pt-1.5">{rows}</ol>
      </TraceContent>
    </Trace>
  )
}

export function AgentTrace({ view, details }: { view: TurnView; details: boolean }) {
  if (!details) {
    return view.live && !view.answer.trim()
      ? <p role="status" className="shimmer w-fit max-w-full truncate text-sm">Working…</p> : null
  }
  if (!view.live && !view.workItems.length && !view.subagents.length) return null
  // Start a fresh, closed disclosure at completion. Later updates retain the user's choice.
  return <WorkLog key={view.live ? "live" : "finished"} view={view} />
}
