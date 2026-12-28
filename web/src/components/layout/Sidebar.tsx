import { useCallback, useEffect, useRef, useState } from "react"
import { Cloud, Laptop, LogOut, Orbit, Search, Settings, SquarePen, Trash2 } from "lucide-react"
import { api } from "@/api/client"
import { subscribe } from "@/api/events"
import type { ProjectedResponse, Status, Thread, User, WorkspaceRef } from "@/api/types"
import { workspaceLabel } from "@/components/chat/workspaces"
import { Button } from "@/components/ui/button"
import { Confirm } from "@/components/ui/confirm"
import { cn, reportError } from "@/lib/utils"
import { ThemeButton } from "./Theme"

interface Props {
  user: User
  threads: Thread[]
  current?: string
  select: (id?: string) => void
  remove: (id: string) => Promise<void>
  openSearch: () => void
  openSettings: () => void
  logout: () => void
}

function Activity({ status }: { status?: Status }) {
  if (!status || status === "succeeded" || status === "canceled") return null
  const labels = { running: "Running", pending: "Pending", waiting_for_user: "Waiting for you", failed: "Failed" }
  return (
    <span role="img" aria-label={labels[status]} title={labels[status]} className={cn("size-1.5 shrink-0 rounded-full",
      status === "waiting_for_user" ? "bg-brand" : status === "failed" ? "bg-destructive" : "bg-primary motion-safe:animate-pulse")} />
  )
}

function WorkspaceIcon({ value }: { value?: WorkspaceRef }) {
  if (value?.kind !== "local" && value?.kind !== "cloud") return null
  const Icon = value.kind === "cloud" ? Cloud : Laptop
  const label = workspaceLabel(value)
  return <span title={label} aria-label={label} role="img" className="text-muted-foreground"><Icon className="size-3.5" /></span>
}

export function Sidebar({ user, threads, current, select, remove, openSearch, openSettings, logout }: Props) {
  return (
    <aside className="flex h-full flex-col gap-3 bg-sidebar p-2.5">
      <div className="flex h-8 items-center gap-2 px-2 font-semibold tracking-tight">
        <Orbit className="size-5 text-brand" /> YumiBot
        <Button variant="ghost" size="icon-sm" className="ml-auto text-muted-foreground" aria-label="Search chats"
          aria-keyshortcuts="Meta+k Control+k" title={/Mac/i.test(navigator.platform) ? "Search chats (⌘K)" : "Search chats (Ctrl+K)"}
          onClick={openSearch}><Search /></Button>
      </div>
      <Button variant="ghost" className="h-8 justify-start text-[13px] has-[>svg]:px-2" onClick={() => select()}>
        <SquarePen /> New chat
      </Button>
      <nav aria-label="Chats" className="flex-1 space-y-0.5 overflow-y-auto">
        <p className="px-2 py-1.5 text-xs font-medium text-muted-foreground">Recent</p>
        {!threads.length && <p className="px-2 text-xs text-muted-foreground">No chats yet</p>}
        {threads.map(thread => (
          <div key={thread.id} className={cn("group flex items-center rounded-md pr-1 hover:bg-accent",
            thread.id === current && "bg-accent")}>
            <Button variant="ghost" aria-current={current === thread.id}
              className="h-8 min-w-0 flex-1 justify-start px-2 text-[13px] font-normal" onClick={() => select(thread.id)}>
              <Activity status={thread.status} />
              <WorkspaceIcon value={thread.workspace} />
              <span className="truncate">{thread.title || "New chat"}</span>
            </Button>
            <Confirm title="Delete this chat?" description="The conversation will be permanently removed."
              action="Delete" onConfirm={() => remove(thread.id)}>
              <Button size="icon-xs" variant="ghost" aria-label={`Delete ${thread.title || "chat"}`}
                className="text-muted-foreground hover:text-destructive lg:opacity-0 lg:group-focus-within:opacity-100 lg:group-hover:opacity-100">
                <Trash2 />
              </Button>
            </Confirm>
          </div>
        ))}
      </nav>
      <footer className="space-y-1 border-t pt-2 text-muted-foreground">
        <div className="flex items-center pl-1">
          <span className="grid size-6 place-items-center rounded-md bg-accent text-xs font-medium text-foreground uppercase">
            {user.username.slice(0, 1)}
          </span>
          <span className="ml-2 flex-1 truncate font-medium text-foreground">{user.username}</span>
          <Button variant="ghost" size="icon-sm" aria-label="Settings" aria-keyshortcuts="Meta+, Control+,"
            title={/Mac/i.test(navigator.platform) ? "Settings (⌘,)" : "Settings (Ctrl+,)"} onClick={openSettings}>
            <Settings />
          </Button>
          <ThemeButton />
          <Button size="icon-sm" variant="ghost" title="Sign out" aria-label="Sign out" onClick={logout}>
            <LogOut className="size-3.5" />
          </Button>
        </div>
      </footer>
    </aside>
  )
}

type ThreadActivity = Pick<Thread, "revision" | "status">

function mergeActivity(thread: Thread, latest?: ThreadActivity) {
  if (!latest || (latest.revision ?? -1) <= (thread.revision ?? -1)) return thread
  return { ...thread, revision: latest.revision, status: latest.status }
}

export function useThreadActivity() {
  const [{ id: current, key, draftWorkspace }, setSelection] = useState<{
    id?: string; key: number; draftWorkspace?: WorkspaceRef
  }>({ key: 0 })
  const [threads, setThreads] = useState<Thread[]>()
  const items = useRef<Thread[] | undefined>(undefined)
  const pending = useRef(new Map<string, ThreadActivity>())
  const version = useRef(0)
  const loading = useRef(false)
  const queued = useRef(false)

  const publish = useCallback((list: Thread[]) => {
    items.current = list
    setThreads(list)
  }, [])

  const reconcileActivity = useCallback(async function refresh() {
    // A new thread may have been created after the in-flight snapshot was taken.
    if (loading.current) {
      queued.current = true
      return
    }
    queued.current = false
    const request = ++version.current
    loading.current = true
    try {
      const { threads } = await api.threads()
      if (request !== version.current) return
      if (!items.current) setSelection(prev => prev.key ? prev : { key: 0, id: threads?.[0]?.id })
      const known = new Map(items.current?.map(item => [item.id, item]))
      publish((threads ?? []).map(thread => {
        const latest = pending.current.get(thread.id) ?? known.get(thread.id)
        pending.current.delete(thread.id)
        return mergeActivity(thread, latest)
      }))
    } catch (error) {
      if (request !== version.current) return
      if (!items.current) publish([])
      reportError(error)
    } finally {
      if (request === version.current) {
        loading.current = false
        if (queued.current) void refresh()
      }
    }
  }, [publish])

  const reportActivity = useCallback((update: ProjectedResponse) => {
    const { thread_id: id, thread_revision: revision, thread_status: status } = update
    if (!id) return
    const list = items.current ?? []
    const index = list.findIndex(t => t.id === id)
    const thread = list[index]
    const queuedEntry = pending.current.get(id)
    const latest = thread ?? queuedEntry
    if (revision !== undefined && revision < (latest?.revision ?? -1)) return
    const samePending = !thread && !!queuedEntry && queuedEntry.revision === revision && queuedEntry.status === status
    const firstTurn = !!thread && (!thread.status || (!thread.revision && revision))
    if (revision !== undefined && status) {
      if (!thread) pending.current.set(id, { revision, status })
      else if (thread.status !== status || thread.revision !== revision) {
        publish(list.with(index, { ...thread, revision, status }))
      }
    }
    if ((!thread && !samePending) || (!update.parent_turn_id && firstTurn && status)) void reconcileActivity()
  }, [publish, reconcileActivity])

  useEffect(() => {
    void reconcileActivity()
    const disconnect = subscribe(reportActivity, online => { if (online) void reconcileActivity() })
    return () => {
      version.current++
      loading.current = false
      disconnect()
    }
  }, [reportActivity, reconcileActivity])

  function change(id: string, thread?: Thread) {
    // A snapshot started before this local mutation can omit or resurrect the chat.
    version.current++
    loading.current = false
    const list = items.current ?? []
    const latest = pending.current.get(id) ?? list.find(t => t.id === id)
    pending.current.delete(id)
    const rest = list.filter(t => t.id !== id)
    publish(thread ? [mergeActivity(thread, latest), ...rest] : rest)
  }

  return { threads, current, key, draftWorkspace, setSelection, change, reportActivity, reconcileActivity }
}
