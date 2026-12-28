import { useCallback, useLayoutEffect, useMemo, useRef, useState } from "react"
import { createPortal } from "react-dom"
import { ArrowDown, LoaderCircle, Orbit } from "lucide-react"
import { groupTurns } from "@/api/events"
import type { Attachment, Bootstrap, Thread, TurnInput, WorkspaceRef } from "@/api/types"
import { useWorkspaceBridge } from "@/components/layout/WorkspaceBridge"
import { Button } from "@/components/ui/button"
import { browserLocalBridge } from "@/lib/browserLocalBridge"
import { cn, reportError } from "@/lib/utils"
import { AssistantTurn } from "./AssistantTurn"
import { Composer } from "./Composer"
import { CopilotPill } from "./CopilotPill"
import { useComposerDraft } from "./useComposerDraft"
import { SubagentInspector } from "./SubagentInspector"
import { useConversation } from "./useConversation"

interface Props {
  config: Bootstrap
  id?: string
  openUsage: (trigger: HTMLElement) => void
  openProviders: (trigger: HTMLElement) => void
  onWorkspaceChange?: (value: WorkspaceRef) => void
  onCreated: (thread: Thread) => void
}

export function ChatThread({ config, id, onCreated, onWorkspaceChange, openProviders, openUsage }: Props) {
  const bridge = useWorkspaceBridge()
  const details = config.policy.show_execution_details
  const chat = useConversation(id, onCreated, details, onWorkspaceChange)
  const { roots, byId, childrenByParentId } = useMemo(() => groupTurns(chat.turns), [chat.turns])
  const resumed = useMemo(() => {
    const seen = new Set<string>()
    const continued = new Set<string>()
    for (const turn of roots) {
      if (turn.resume_of_turn_id && seen.has(turn.resume_of_turn_id) && !turn.turn_id.startsWith("pending-")) {
        continued.add(turn.resume_of_turn_id)
      }
      seen.add(turn.turn_id)
    }
    return continued
  }, [roots])
  const [selectedStack, setSelectedStack] = useState<string[]>([])
  const selected = byId.get(selectedStack[selectedStack.length - 1])
  const inspectingParent = byId.get(selectedStack[0])?.parent_turn_id
  const selectSubagent = useCallback((turnId: string) => {
    setSelectedStack(stack => [...stack, turnId])
  }, [])
  useLayoutEffect(() => setSelectedStack([]), [id, details])

  const viewport = useRef<HTMLDivElement>(null)
  const content = useRef<HTMLDivElement>(null)
  const sticky = useRef(true)
  const [away, setAway] = useState(false)

  function scrollDown() {
    const el = viewport.current
    if (el) el.scrollTop = el.scrollHeight
  }

  const onSend = useCallback(async (input: TurnInput, attachments?: Attachment[]) => {
    sticky.current = true
    await chat.send(input, attachments)
    scrollDown()
  }, [chat.send])
  const draft = useComposerDraft({
    config, workspace: chat.workspace, running: !!chat.running, onUpload: chat.upload, onSend, onStop: chat.stop,
  })
  useLayoutEffect(() => bridge.registerSnip(file => draft.attachFiles([file])), [bridge.registerSnip, draft.attachFiles])

  function trackPosition() {
    const el = viewport.current
    if (!el) return
    sticky.current = el.scrollHeight - el.scrollTop - el.clientHeight < 64
    setAway(!sticky.current)
  }

  useLayoutEffect(() => {
    const observer = new ResizeObserver(() => {
      if (sticky.current) scrollDown()
      else trackPosition()
    })
    observer.observe(content.current!)
    observer.observe(viewport.current!)
    return () => observer.disconnect()
  }, [])

  const empty = !roots.length && !chat.loading && !chat.failed
  return (
    <div ref={viewport} className="min-h-0 flex-1 overflow-y-auto" onClickCapture={e => {
      // Keep the trigger in view when the user opens a log or a long command.
      if (e.currentTarget.contains(e.target as Node) && (e.target as Element).closest('[data-slot="trace"] button[aria-expanded="false"]')) sticky.current = false
    }} onScroll={trackPosition}>
      <div ref={content} className="mx-auto flex min-h-full w-full max-w-3xl flex-col gap-7 px-5 pt-6 sm:px-8">
        {chat.loading && <LoaderCircle aria-label="Loading chat" className="m-auto size-5 animate-spin text-muted-foreground" />}
        {chat.failed && <Button className="mx-auto" variant="outline" onClick={chat.refresh}>Reload chat</Button>}
        {roots.map(turn => (
          <AssistantTurn threadId={id} key={turn.turn_id} turn={turn} details={details}
            resumed={resumed.has(turn.turn_id)} providers={draft.selection.providers}
            disabled={draft.running || draft.busy || draft.deviceOffline} onSend={draft.sendAction}
            subagents={childrenByParentId.get(turn.turn_id)} onSelectSubagent={selectSubagent}
            inspecting={inspectingParent === turn.turn_id} />
        ))}
        {empty && (
          <div className="mt-auto text-center">
            <Orbit className="mx-auto mb-3 size-8 text-brand" strokeWidth={1.5} />
            <h1 className="text-xl font-semibold tracking-tight">What can I help with?</h1>
            <p className="mt-1.5 text-xs text-muted-foreground">Research a topic, edit a file, or use your cloud computer.</p>
          </div>
        )}
        <div className={cn("sticky bottom-0 z-10 shrink-0 pb-6 empty:hidden", empty ? "mb-auto" : "mt-auto")}>
          {away && <Button variant="outline" size="icon-sm" aria-label="Jump to latest" onClick={scrollDown}
            className="absolute -top-11 left-1/2 -translate-x-1/2 rounded-full border-border/75 bg-card/70 shadow-md backdrop-blur-xl backdrop-saturate-200 dark:bg-card/70">
            <ArrowDown />
          </Button>}
          {chat.offline && <p role="status" className="mb-2 text-center text-xs text-muted-foreground">Reconnecting…</p>}
          {draft.deviceOffline && <div role="status" className="mb-2 text-center text-xs text-muted-foreground">
            Local folder disconnected — open it again to continue
            {browserLocalBridge.isSupported() && (
              <Button variant="link" size="xs" onClick={() => {
                void browserLocalBridge.reconnectFolder(chat.workspace?.device_id, chat.workspace?.root_id)
                  .then(ok => { if (ok) bridge.reconcileActivity() }).catch(reportError)
              }}>Reconnect folder</Button>
            )}
            <Button variant="link" size="xs" onClick={bridge.reconcileActivity}>Refresh</Button>
          </div>}
          {!chat.loading && <Composer config={config} chooseWorkspace={chat.chooseWorkspace}
            openUsage={openUsage} openProviders={openProviders} draft={draft} />}
        </div>
      </div>
      {bridge.copilotHost && !chat.loading && createPortal(
        <CopilotPill draft={draft} roots={roots} threadId={id} details={details} resumed={resumed} />,
        bridge.copilotHost,
      )}
      {details && selected?.parent_turn_id && (
        <SubagentInspector threadId={id} turn={selected} subagents={childrenByParentId.get(selected.turn_id)}
          triggerId={selectedStack[0]} onSelectSubagent={selectSubagent} onClose={() => setSelectedStack([])}
          onBack={selectedStack.length > 1 ? () => setSelectedStack(stack => stack.slice(0, -1)) : undefined} />
      )}
    </div>
  )
}
