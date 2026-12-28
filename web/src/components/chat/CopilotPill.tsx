import { ChevronUp, Orbit } from "lucide-react"
import { active } from "@/api/events"
import type { Turn } from "@/api/types"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { DraftForm } from "./Composer"
import { deriveTurnView } from "./deriveTurnView"
import { MiniConversation } from "./MiniConversation"
import { describe } from "./WorkEntry"
import type { ComposerDraft } from "./useComposerDraft"

interface Props {
  draft: ComposerDraft
  roots: Turn[]
  resumed: Set<string>
  threadId?: string
  details: boolean
}

export function CopilotPill({ draft, roots, resumed, threadId, details }: Props) {
  const running = roots.findLast(turn => active(turn.status))
  const activity = details && running && deriveTurnView(running, details).currentActivity
  const waiting = roots.some(turn => turn.status === "waiting_for_user" && !resumed.has(turn.turn_id))
  const status = draft.deviceOffline ? "Local folder disconnected — open it again to continue" : activity ? describe(activity).label :
    running || draft.running ? "Working…" : waiting ? "Waiting for you" : "Ready"
  return (
    <Collapsible aria-label="Copilot"
      className="pointer-events-auto absolute inset-x-0 bottom-4 z-10 mx-auto w-[min(32rem,calc(100%-1.5rem))] rounded-3xl border border-border/70 bg-card/80 p-2 text-card-foreground shadow-xl shadow-foreground/15 ring-1 ring-inset ring-background/70 backdrop-blur-2xl backdrop-saturate-200 focus-within:border-ring">
      <CollapsibleTrigger className="group flex w-full items-center gap-2 rounded-xl px-2 py-1 text-xs text-muted-foreground hover:bg-muted/60">
        <Orbit className="size-3.5 shrink-0 text-brand" />
        <span role="status" className="min-w-0 flex-1 truncate text-left">{status}</span>
        <ChevronUp className="size-4 shrink-0 transition-transform group-data-[state=open]:rotate-180" />
      </CollapsibleTrigger>
      <CollapsibleContent>
        <MiniConversation roots={roots} resumed={resumed} threadId={threadId}
          disabled={draft.busy || draft.running || draft.deviceOffline} onSend={draft.sendAction} />
      </CollapsibleContent>
      <DraftForm draft={draft} compact />
    </Collapsible>
  )
}
