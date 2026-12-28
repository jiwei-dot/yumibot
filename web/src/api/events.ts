import type { ProjectedResponse, Status, Turn } from "./types"

export function socketURL(path: string) {
  const url = new URL(path, location.href)
  url.protocol = location.protocol === "https:" ? "wss:" : "ws:"
  return url.href
}

export function active(status: Status): status is "pending" | "running" {
  return status === "pending" || status === "running"
}

// Replays may overlap the live stream. Sequence numbers are local to each turn.
export function mergeTurn(turn: Turn, update: ProjectedResponse): Turn {
  if (turn.turn_id !== update.turn_id) return turn
  const events = new Map((turn.events ?? []).map(event => [event.sequence, event]))
  for (const event of update.events ?? []) {
    if (event.turn_id === turn.turn_id) events.set(event.sequence, event)
  }
  return {
    ...turn,
    ...update,
    status: active(turn.status) && update.status !== "pending" ? update.status ?? turn.status : turn.status,
    events: [...events.values()].sort((a, b) => a.sequence - b.sequence),
  }
}

export function subscribe(onUpdate: (response: ProjectedResponse) => void, onConnection: (online: boolean) => void) {
  let socket: WebSocket
  let timer: number
  let retries = 0
  let stopped = false

  function connect() {
    socket = new WebSocket(socketURL("/api/events"))
    socket.onopen = () => {
      retries = 0
      onConnection(true)
    }
    socket.onmessage = ({ data }) => {
      try {
        const update: ProjectedResponse = JSON.parse(data)
        if (update.turn_id) onUpdate(update)
      } catch { /* Ignore malformed frames. */ }
    }
    socket.onclose = () => {
      if (stopped) return
      onConnection(false)
      timer = window.setTimeout(connect, Math.min(1000 * 2 ** retries++, 15000))
    }
  }
  connect()
  return () => {
    stopped = true
    clearTimeout(timer)
    socket.onmessage = socket.onopen = null
    socket.close()
  }
}

// A policy change can race an older history response, POST or socket frame.
export function projectTurn(turn: Turn, details: boolean): Turn {
  if (details) return turn
  const { turn_id, status, error } = turn
  const events = turn.events?.filter(event => event.kind !== "detail" && event.kind !== "progress")
    .map(({ work: _, ...event }) => event)
  return {
    turn_id, status, events,
    ...(turn.thread_id && { thread_id: turn.thread_id }),
    ...(turn.thread_status && { thread_status: turn.thread_status }),
    ...(turn.thread_revision !== undefined && { thread_revision: turn.thread_revision }),
    ...(turn.created_at && { created_at: turn.created_at }),
    ...(!turn.parent_turn_id && turn.prompt && { prompt: turn.prompt }),
    ...(!turn.parent_turn_id && turn.review_of_turn_id && { review_of_turn_id: turn.review_of_turn_id }),
    ...(!turn.parent_turn_id && turn.resume_of_turn_id && { resume_of_turn_id: turn.resume_of_turn_id }),
    ...(!turn.parent_turn_id && turn.attachments?.length && { attachments: turn.attachments }),
    ...(error && { error }),
  }
}

// The socket is shared by all threads. Attach matching root turns or children of known parents.
export function applyUpdate(turns: Turn[], update: ProjectedResponse, threadId?: string) {
  const index = turns.findIndex(turn => turn.turn_id === update.turn_id)
  if (index >= 0) return turns.with(index, mergeTurn(turns[index], update))
  if (update.parent_turn_id && turns.some(turn => turn.turn_id === update.parent_turn_id)) return [...turns, update]
  if (!update.parent_turn_id && threadId && update.thread_id === threadId) return [...turns, update]
  return turns
}

export function groupTurns(turns: Turn[]) {
  const byId = new Map(turns.map(turn => [turn.turn_id, turn]))
  const childrenByParentId = new Map<string, Turn[]>()
  const roots: Turn[] = []
  for (const turn of turns) {
    const parentId = turn.parent_turn_id
    if (!parentId) roots.push(turn)
    else if (parentId !== turn.turn_id && byId.has(parentId)) {
      const siblings = childrenByParentId.get(parentId) ?? []
      siblings.push(turn)
      childrenByParentId.set(parentId, siblings)
    }
  }
  return { roots, byId, childrenByParentId }
}
