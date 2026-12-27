import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react"
import { api } from "@/api/client"
import { active, applyUpdate, mergeTurn, projectTurn, subscribe } from "@/api/events"
import type { ProjectedResponse, Thread, Turn, TurnInput } from "@/api/types"
import { reportError } from "@/lib/utils"

export function useConversation(initial: string | undefined, created: (thread: Thread) => void, details: boolean) {
  const [turns, setTurns] = useState<Turn[]>([])
  const [loading, setLoading] = useState(!!initial)
  const [offline, setOffline] = useState(false)
  const [failed, setFailed] = useState(false)
  const thread = useRef(initial)
  const creating = useRef<Promise<string> | null>(null)
  const pending = useRef(new Map<string, ProjectedResponse>())
  const policy = useRef(details)
  const revision = useRef(0)
  const reading = useRef(false)
  const sending = useRef(false)

  // A socket frame can beat both the history snapshot and the POST response.
  function applyBuffered(turns: Turn[]) {
    let snapshot = turns
    for (const update of pending.current.values()) snapshot = applyUpdate(snapshot, update)
    return snapshot
  }

  const refresh = useCallback(async () => {
    if (!thread.current) return
    const version = ++revision.current
    reading.current = true
    try {
      const { turns } = await api.history(thread.current)
      if (version !== revision.current) return
      const snapshot = (turns ?? []).filter(turn => policy.current || !turn.parent_turn_id)
        .map(turn => projectTurn(turn, policy.current))
      setTurns(applyBuffered(snapshot))
      setFailed(false)
    } catch (error) {
      if (version !== revision.current) return
      setFailed(true)
      reportError(error)
    } finally {
      if (version === revision.current) {
        reading.current = false
        setLoading(false)
        if (!sending.current) pending.current.clear()
      }
    }
  }, [])

  useLayoutEffect(() => {
    policy.current = details
    pending.current.clear()
    setTurns([])
    void refresh()
    const disconnect = subscribe(frame => {
      if (!details && frame.parent_turn_id) return
      const update = projectTurn(frame, details)
      if (sending.current || reading.current) {
        const previous = pending.current.get(update.turn_id)
        pending.current.set(update.turn_id, previous ? mergeTurn(previous, update) : update)
      }
      setTurns(prev => applyUpdate(prev, update))
    }, online => {
      setOffline(!online)
      if (online) void refresh()
    })
    return () => { revision.current++; disconnect() }
  }, [refresh, details])

  function ensureThread(title?: string) {
    if (thread.current) return Promise.resolve(thread.current)
    creating.current ??= api.create(title).then(result => {
      thread.current = result.thread.id
      created(result.thread)
      return result.thread.id
    }).finally(() => { creating.current = null })
    return creating.current
  }

  async function send(input: TurnInput) {
    const id = await ensureThread(input.prompt.slice(0, 60))
    sending.current = true
    try {
      const { turn } = await api.send(id, input)
      const next = projectTurn({ ...turn, prompt: input.prompt }, policy.current)
      const buffered = applyBuffered([next])
      setTurns(prev => [...prev.filter(t => !buffered.some(item => item.turn_id === t.turn_id)), ...buffered])
    } finally {
      sending.current = false
      void refresh()
    }
  }

  // Only root turns carry the user prompt. Stop must cancel the whole task tree.
  const running = turns.findLast(turn => !turn.parent_turn_id && active(turn.status))
    ?? turns.findLast(turn => active(turn.status))
  useEffect(() => {
    if (!offline || !running) return
    const timer = window.setInterval(refresh, 5000)
    return () => clearInterval(timer)
  }, [offline, running, refresh])

  return {
    turns, loading, offline, failed, refresh, send, running,
    upload: async (file: File) => api.upload(await ensureThread(), file),
    stop: async () => {
      if (running) await api.cancel(running.turn_id)
      await refresh()
    },
  }
}
