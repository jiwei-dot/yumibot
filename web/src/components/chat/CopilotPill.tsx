import { ChevronUp, Orbit } from "lucide-react"
import { active } from "@/api/events"
import type { Turn } from "@/api/types"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { IridescentFrame, type IridescentTone } from "@/components/ui/iridescent-frame"
import { cn } from "@/lib/utils"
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
  const working = Boolean(running || draft.running)
  const tone: IridescentTone = draft.deviceOffline ? "offline" : working ? "working" : waiting ? "waiting" : "ready"
  const status = draft.deviceOffline ? "Local folder disconnected — open it again to continue" : activity ? describe(activity).label :
    working ? "Working…" : waiting ? "Waiting for you" : "Ready"
  return (
    <IridescentFrame tone={tone} className="pointer-events-auto w-full" innerClassName="p-2">
      <Collapsible aria-label="Copilot">
        <CollapsibleTrigger className="group flex w-full items-center gap-2 rounded-xl px-2 py-1 text-[13px] font-medium text-card-foreground hover:bg-muted/65">
          <span className="relative flex size-4 shrink-0 items-center justify-center">
            {tone === "working" && (
              <span aria-hidden="true"
                className="absolute inset-0 rounded-full bg-primary/35 blur-[3px] motion-safe:animate-[breathe_2.4s_ease-in-out_infinite] motion-reduce:hidden" />
            )}
            <Orbit className={cn("relative size-3.5",
              tone === "offline" ? "text-destructive" : "text-brand",
              tone === "working" && "motion-safe:animate-spin [animation-duration:3.6s]")} />
          </span>
          <span role="status" className={cn("min-w-0 flex-1 truncate text-left", tone === "working" && "shimmer")}>{status}</span>
          <ChevronUp className="size-4 shrink-0 text-muted-foreground transition-transform group-data-[state=open]:rotate-180" />
        </CollapsibleTrigger>
        <CollapsibleContent className="overflow-hidden motion-safe:data-[state=open]:animate-collapsible-down motion-safe:data-[state=closed]:animate-collapsible-up">
          <MiniConversation roots={roots} resumed={resumed} threadId={threadId}
            disabled={draft.busy || draft.running || draft.deviceOffline} onSend={draft.sendAction} />
        </CollapsibleContent>
        <DraftForm draft={draft} compact />
      </Collapsible>
    </IridescentFrame>
  )
}
