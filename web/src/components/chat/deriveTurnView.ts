import type { ProjectedEvent, ProjectedWork, Turn } from "@/api/types"
import { active } from "@/api/events"

export interface WorkItem extends ProjectedWork {
  sequence: number
  text: string
}

const noise = /^(?:working|waiting)(?:…|\.{3})?$|^(?:command_execution|agent_message|reasoning|file_change|mcp_tool_call|web_search|todo_list|tool_use|tool_result)$/i

function clean(value?: string) {
  const text = value?.trim()
  return text && !noise.test(text) ? text : undefined
}

function normalizeWork(events: ProjectedEvent[], status: Turn["status"]) {
  const items: WorkItem[] = []
  const byId = new Map<string, WorkItem>()
  let legacy: string | undefined
  let current: WorkItem | undefined
  for (const event of events) {
    if (event.kind !== "detail" && event.kind !== "progress") continue
    const { work, sequence } = event
    const text = clean(event.text)
    const name = clean(work?.name)
    const target = clean(work?.target)
    const id = work?.id?.trim() || undefined
    const previous = id && byId.get(id)
    if (previous) {
      if (work?.phase) previous.phase = work.phase
      if (name) previous.name = name
      if (target) previous.target = target
      if (text) previous.text = text
      current = previous
      legacy = undefined
      continue
    }
    const description = text ?? target ?? name
    if (!description) continue
    if (!work && text === legacy) continue
    legacy = work ? undefined : text
    current = {
      sequence, id, kind: work?.kind ?? "commentary", phase: work?.phase,
      name, target, text: description,
    }
    items.push(current)
    if (id) byId.set(id, current)
  }

  if (!active(status)) {
    const finalPhase = status === "waiting_for_user" ? "succeeded" : status
    for (const item of items) {
      if (item.phase === "running") item.phase = finalPhase
    }
    return { workItems: items, currentActivity: undefined }
  }
  const latest = current?.phase === "running" ? current : items.findLast(item => item.phase === "running")
  return { workItems: items, currentActivity: latest ?? (current?.phase ? undefined : current) }
}

export function deriveTurnView(turn: Turn, details: boolean, children: Turn[] = []) {
  const events = turn.events ?? []
  const live = active(turn.status)
  const startedAt = turn.created_at || events.find(event => event.time)?.time
  const terminal = events.findLast(event => event.kind === "status" && event.status && !active(event.status))
  const handoff = events.findLast(event => event.kind === "status" && event.handoff)?.handoff
  const deliverables = terminal?.deliverables ?? []
  const finishedAt = live ? undefined : terminal?.time || events.findLast(event => event.time)?.time
  const answer = events.filter(event => event.kind === "answer").map(event => event.text).join("")
  const files = events.flatMap(event => event.kind === "file" && event.file ? [event.file] : [])
  const message = events.findLast(event => event.kind === "error")?.text
  const error = turn.error ?? (message ? { code: "", message } : undefined)
  const { workItems, currentActivity } = normalizeWork(details ? events : [], turn.status)
  return { answer, files, handoff, deliverables, live, currentActivity, workItems, startedAt, finishedAt, error, subagents: details ? children : [] }
}

export type TurnView = ReturnType<typeof deriveTurnView>
