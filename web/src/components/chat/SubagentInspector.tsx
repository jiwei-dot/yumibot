import { useEffect, useRef } from "react"
import { ArrowLeft } from "lucide-react"
import type { Turn } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Elapsed, seconds } from "./AgentTrace"
import { AssistantTurn } from "./AssistantTurn"
import { deriveTurnView, type TurnView } from "./deriveTurnView"
import { subagentInfo } from "./SubagentRow"

interface Props {
  threadId?: string
  turn: Turn
  subagents?: Turn[]
  triggerId: string
  onClose: () => void
  onBack?: () => void
  onSelectSubagent: (turnId: string) => void
}

function Status({ status, view }: { status: Turn["status"]; view: TurnView }) {
  const start = Date.parse(view.startedAt ?? "")
  const end = Date.parse(view.finishedAt ?? "")
  if (view.live) return <Elapsed start={start} label="Running" />
  const label = status === "failed" ? "Failed" : status === "canceled" ? "Stopped" : "Completed"
  return <span className="tabular-nums">{label}{end >= start && ` in ${seconds(start, end)}s`}</span>
}

export function SubagentInspector({ threadId, turn, subagents, triggerId, onClose, onBack, onSelectSubagent }: Props) {
  const view = deriveTurnView(turn, true, subagents)
  const { provider, ProviderIcon, title } = subagentInfo(turn)
  const metadata = [...new Set([provider?.name, turn.model, turn.effort, turn.role])]
    .filter(value => value && value !== title).join(" · ")
  const heading = useRef<HTMLHeadingElement>(null)
  useEffect(() => { heading.current?.focus() }, [turn.turn_id])

  return (
    <Sheet open onOpenChange={open => { if (!open) onClose() }}>
      <SheetContent side="right" className="w-full gap-0 sm:max-w-[640px]"
        onOpenAutoFocus={event => { event.preventDefault(); heading.current?.focus() }}
        onCloseAutoFocus={event => {
          event.preventDefault()
          document.getElementById(`subagent-${triggerId}`)?.focus()
        }}>
        <SheetHeader className="shrink-0 border-b px-5 pr-12">
          {onBack && <Button variant="ghost" size="xs" className="-ml-2 w-fit" onClick={onBack}>
            <ArrowLeft /> Back
          </Button>}
          <SheetTitle ref={heading} tabIndex={-1} className="flex items-center gap-2 outline-none">
            <ProviderIcon className="size-4 shrink-0" />
            <span className="min-w-0 truncate" title={title}>{title}</span>
          </SheetTitle>
          <SheetDescription className="text-xs wrap-anywhere">
            {metadata && `${metadata} · `}<Status key={turn.turn_id} status={turn.status} view={view} />
          </SheetDescription>
        </SheetHeader>
        <div key={turn.turn_id} className="min-h-0 flex-1 overflow-y-auto px-5 py-6">
          <AssistantTurn threadId={threadId} turn={turn} details subagents={subagents}
            onSelectSubagent={onSelectSubagent} />
        </div>
      </SheetContent>
    </Sheet>
  )
}
