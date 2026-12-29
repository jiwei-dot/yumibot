import { useEffect, useLayoutEffect, useRef, useState } from "react"
import { Check, ChevronUp, Orbit } from "lucide-react"
import { active } from "@/api/events"
import type { Turn } from "@/api/types"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { phaseDuration, type VisualPhase } from "@/components/ui/iridescent-frame"
import { cn } from "@/lib/utils"
import { DraftForm } from "./Composer"
import { deriveTurnView } from "./deriveTurnView"
import { MiniConversation } from "./MiniConversation"
import { describe } from "./WorkEntry"
import type { ComposerDraft } from "./useComposerDraft"

interface Props {
  onPhase?: (phase: VisualPhase) => void
  draft: ComposerDraft
  roots: Turn[]
  resumed: Set<string>
  threadId?: string
  details: boolean
}

type Interaction = "idle" | "focused" | "typing"
type Motion = { phase: "launching" } | { phase: "completing"; turnId: string }

function completionLabel(turn?: Turn) {
  if (!turn) return "Done"
  const line = deriveTurnView(turn, false).answer.trim().split(/\r?\n/, 1)[0]
  if (/^(```|~~~|<|\||!\[)/.test(line)) return "Done"
  const snippet = line.replace(/^(?:#{1,6}|>|[-*+])\s+/, "")
    .replace(/\[([^\]]+)\]\([^)]+\)/g, "$1").replace(/\*\*|__|`/g, "").trim()
  return /[\p{L}\p{N}]/u.test(snippet) ? `Done · ${snippet}` : "Done"
}

function usePillPhase({ draft, roots, threadId }: Props, running: Turn | undefined, waiting: boolean) {
  const working = Boolean(running || draft.running)
  const previous = useRef<{ threadId?: string; working: boolean; running?: Turn }>(undefined)
  const consumed = useRef(new Set<string>())
  const [motion, setMotion] = useState<Motion>()
  const [interaction, setInteraction] = useState<Interaction>("idle")
  const settle = useRef<ReturnType<typeof setTimeout>>(undefined)

  function interact(state: Interaction) {
    clearTimeout(settle.current)
    setInteraction(state)
    if (state !== "idle" && motion?.phase === "completing") setMotion(undefined)
    if (state === "typing") settle.current = setTimeout(() => setInteraction("focused"), 650)
  }
  useEffect(() => () => clearTimeout(settle.current), [])
  useEffect(() => {
    if (!motion) return
    const timer = setTimeout(() => setMotion(undefined), phaseDuration[motion.phase])
    return () => clearTimeout(timer)
  }, [motion])

  useLayoutEffect(() => {
    const prior = previous.current
    previous.current = { threadId, working, running }
    const reset = !prior || prior.threadId !== threadId
    if (reset) consumed.current.clear()
    if (reset || (waiting && !working)) {
      setMotion(undefined)
    } else if (!prior.working && working) {
      setMotion({ phase: "launching" })
    } else if (prior.working && !working) {
      const last = prior.running
      // A fast POST can replace the optimistic root directly with its terminal response.
      const result = last?.turn_id.startsWith("pending-")
        ? roots.findLast(turn => !consumed.current.has(turn.turn_id) && turn.prompt === last.prompt &&
            turn.resume_of_turn_id === last.resume_of_turn_id && turn.review_of_turn_id === last.review_of_turn_id)
        : roots.find(turn => turn.turn_id === last?.turn_id)
      const done = result?.status === "succeeded" && !consumed.current.has(result.turn_id) &&
        (!result.thread_id || result.thread_id === threadId)
      setMotion(done ? { phase: "completing", turnId: result.turn_id } : undefined)
    }
    if (reset || prior.working !== working) {
      clearTimeout(settle.current)
      setInteraction("idle")
    }
    // A socket reply may already be present while the temporary root still exists.
    if (reset || !working) {
      for (const turn of roots) if (!active(turn.status)) consumed.current.add(turn.turn_id)
    }
  }, [threadId, roots, running, working, waiting])

  const hasDraft = Boolean(draft.prompt || draft.files.length)
  const phase: VisualPhase = working ? motion?.phase === "launching" ? "launching" : "working" :
    waiting ? "waiting" : motion?.phase === "completing" ? "completing" :
    interaction === "idle" ? "ready" : interaction === "typing" ? "typing" : hasDraft ? "composing" : "focused"
  const completed = motion?.phase === "completing" ? roots.find(turn => turn.turn_id === motion.turnId) : undefined
  return { phase, completed, interact, dismiss: () => setMotion(undefined) }
}

export function CopilotPill(props: Props) {
  const { draft, roots, resumed, threadId, details } = props
  const running = roots.findLast(turn => active(turn.status))
  const activity = details && running && deriveTurnView(running, details).currentActivity
  const waiting = roots.some(turn => turn.status === "waiting_for_user" && !resumed.has(turn.turn_id))
  const { phase, completed, interact, dismiss } = usePillPhase(props, running, waiting)
  const { onPhase } = props
  useLayoutEffect(() => { onPhase?.(phase) }, [onPhase, phase])
  useLayoutEffect(() => () => onPhase?.("ready"), [onPhase])
  const working = phase === "launching" || phase === "working"
  const done = phase === "completing"
  const Icon = done ? Check : Orbit
  const status = working ? activity ? describe(activity).label : "Working…" :
    done ? completionLabel(completed) : waiting ? "Waiting for you" : "Chat"
  return (
    <div data-slot="copilot-panel" data-phase={phase}
      className="pointer-events-auto max-h-[65dvh] w-full overflow-y-auto rounded-3xl border bg-card p-2 text-card-foreground shadow-xl">
      <Collapsible defaultOpen aria-label="Copilot" onClickCapture={done ? dismiss : undefined}>
        <CollapsibleTrigger className="group flex w-full items-center gap-2 rounded-xl px-2 py-1 text-[13px] font-medium text-card-foreground hover:bg-muted/65">
          <Icon className={cn("size-3.5 shrink-0 text-brand",
            working && "motion-safe:animate-[pulse_2.8s_ease-in-out_infinite]")} />
          <span role="status" className={cn("min-w-0 flex-1 truncate text-left", working && "shimmer")}>{status}</span>
          <ChevronUp className="size-4 shrink-0 text-muted-foreground motion-safe:transition-transform group-data-[state=open]:rotate-180" />
        </CollapsibleTrigger>
        <CollapsibleContent className="overflow-hidden motion-safe:data-[state=open]:animate-collapsible-down motion-safe:data-[state=closed]:animate-collapsible-up">
          <MiniConversation roots={roots} resumed={resumed} threadId={threadId}
            disabled={draft.busy || draft.running} onSend={draft.sendAction} />
        </CollapsibleContent>
        <DraftForm draft={draft} compact onInteraction={interact} />
      </Collapsible>
    </div>
  )
}
