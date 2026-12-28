import { useCallback, useEffect, useEffectEvent, useLayoutEffect, useRef, useState } from "react"
import { api } from "@/api/client"
import { active, applyUpdate, mergeTurn, projectTurn, subscribe } from "@/api/events"
import type { Attachment, ProjectedResponse, Thread, Turn, TurnInput, WorkspaceRef } from "@/api/types"
import { useWorkspaceBridge } from "@/components/layout/WorkspaceBridge"
import { reportError } from "@/lib/utils"
import { noWorkspace, workspaceSelection } from "./workspaces"

export function useConversation(initial: string | undefined, created: (thread: Thread) => void, details: boolean,
  onWorkspaceChange?: (value: WorkspaceRef) => void) {
  const bridge = useWorkspaceBridge()
  const reportActivity = useEffectEvent(bridge.reportActivity)
  const onCreated = useRef(created)
  useLayoutEffect(() => { onCreated.current = created }, [created])
  const [turns, setTurns] = useState<Turn[]>([])
  const [loading, setLoading] = useState(!!initial)
  const [offline, setOffline] = useState(false)
  const [failed, setFailed] = useState(false)
  const thread = useRef(initial)
  const creating = useRef<Promise<string> | null>(null)
  const choice = useRef(noWorkspace)
  const [workspace, setWorkspace] = useState(noWorkspace)
  const [bound, setBound] = useState(!!initial)

  function choose(value: WorkspaceRef) {
    if (thread.current || creating.current) return
    choice.current = value
    setWorkspace(value)
    onWorkspaceChange?.(value)
  }

  const pending = useRef(new Map<string, ProjectedResponse>())
  const accepted = useRef(new Map<string, Turn>())
  const policy = useRef(details)
  const revision = useRef(0)
  const reading = useRef(false)
  const sending = useRef(false)
  const optimistic = useRef(0)

  // A socket frame can beat both the history snapshot and the POST response.
  const refresh = useCallback(async () => {
    if (!thread.current) return
    const version = ++revision.current
    reading.current = true
    try {
      const { turns } = await api.history(thread.current)
      if (version !== revision.current) return
      let snapshot = (turns ?? []).filter(turn => policy.current || !turn.parent_turn_id)
        .map(turn => projectTurn(turn, policy.current))
      // History can lag the POST. Keep accepted roots (especially resumes) until history includes them.
      for (const turn of snapshot) accepted.current.delete(turn.turn_id)
      snapshot.push(...accepted.current.values())
      for (const update of pending.current.values()) snapshot = applyUpdate(snapshot, update, thread.current)
      setTurns(prev => {
        const pendingLocal = sending.current ? prev.filter(t => t.turn_id.startsWith("pending-")) : []
        return pendingLocal.length ? [...snapshot, ...pendingLocal] : snapshot
      })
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
    accepted.current.clear()
    setTurns([])
    void refresh()
    const disconnect = subscribe(frame => {
      if (!details && frame.parent_turn_id) return
      const update = projectTurn(frame, details)
      reportActivity(update)
      const threadId = thread.current
      const local = accepted.current.get(update.turn_id)
      if (local) accepted.current.set(update.turn_id, mergeTurn(local, update))
      if (sending.current || reading.current) {
        const previous = pending.current.get(update.turn_id)
        pending.current.set(update.turn_id, previous ? mergeTurn(previous, update) : update)
      }
      setTurns(prev => applyUpdate(prev, update, threadId))
    }, online => {
      setOffline(!online)
      if (online) void refresh()
    })
    return () => { revision.current++; disconnect() }
  }, [refresh, details])

  const ensureThread = useCallback((title?: string) => {
    if (thread.current) return Promise.resolve(thread.current)
    if (creating.current) return creating.current
    // Pin the exact identifiers before yielding to another upload, send or picker callback.
    const selected = choice.current
    setBound(true)
    creating.current = api.create(title, workspaceSelection(selected)).then(({ thread: result }) => {
      thread.current = result.id
      const workspace = result.workspace ?? selected
      setWorkspace(workspace)
      onCreated.current({ ...result, workspace })
      return result.id
    }).finally(() => {
      creating.current = null
      if (!thread.current) setBound(false)
    })
    return creating.current
  }, [])

  const upload = useCallback(async (file: File) => api.upload(await ensureThread(), file), [ensureThread])

  const send = useCallback(async (input: TurnInput, attachments?: Attachment[]) => {
    const tempId = `pending-${++optimistic.current}`
    const placeholder: Turn = {
      attachments, review_of_turn_id: input.review_of_turn_id, resume_of_turn_id: input.resume_of_turn_id,
      turn_id: tempId, prompt: input.prompt, status: "running", created_at: new Date().toISOString(), events: [],
    }
    sending.current = true
    setTurns(prev => [...prev, placeholder])
    let sent = false
    try {
      const id = await ensureThread(input.prompt.slice(0, 60))
      const { turn } = await api.send(id, input)
      sent = true
      const next = projectTurn({ ...placeholder, ...turn, prompt: input.prompt }, policy.current)
      const buffered = pending.current.get(next.turn_id)
      const confirmed = buffered ? mergeTurn(next, buffered) : next
      accepted.current.set(confirmed.turn_id, confirmed)
      setTurns(prev => {
        const withoutPlaceholder = prev.filter(t => t.turn_id !== tempId)
        const existing = withoutPlaceholder.find(t => t.turn_id === confirmed.turn_id)
        if (!existing) return [...withoutPlaceholder, confirmed]
        return withoutPlaceholder.map(t => t === existing ? mergeTurn(confirmed, existing) : t)
      })
    } catch (error) {
      setTurns(prev => prev.filter(t => t.turn_id !== tempId))
      throw error
    } finally {
      sending.current = false
      if (sent) void refresh()
      else if (!reading.current) pending.current.clear()
    }
  }, [ensureThread, refresh])

  // Only root turns carry the user prompt. Stop must cancel the whole task tree.
  const running = turns.findLast(turn => !turn.parent_turn_id && !turn.turn_id.startsWith("pending-") && active(turn.status))
    ?? turns.findLast(turn => !turn.turn_id.startsWith("pending-") && active(turn.status))
  useEffect(() => {
    if (!offline || !running) return
    const timer = window.setInterval(refresh, 5000)
    return () => clearInterval(timer)
  }, [offline, running, refresh])

  return {
    turns, loading, offline, failed, refresh, send, running,
    upload, workspace: initial ? bridge.activeWorkspace : workspace,
    chooseWorkspace: bound ? undefined : choose,
    stop: async () => {
      if (running) await api.cancel(running.turn_id)
      await refresh()
    },
  }
}
