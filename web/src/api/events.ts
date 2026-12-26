import type { ProjectedResponse, Status, Turn } from "./types"

export function socketURL(path: string) {
  const url = new URL(path, location.href)
  url.protocol = location.protocol === "https:" ? "wss:" : "ws:"
  return url.href
}

export function active(status: Status) {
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
