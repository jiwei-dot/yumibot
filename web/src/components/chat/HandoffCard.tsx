import { ArrowRight, Check, Monitor } from "lucide-react"
import type { ProjectedHandoff } from "@/api/types"
import { useWorkspaceBridge } from "@/components/layout/WorkspaceBridge"
import { Button } from "@/components/ui/button"
import type { ComposerDraft } from "./useComposerDraft"

interface Props {
  turnId: string
  handoff: ProjectedHandoff
  resumed?: boolean
  disabled?: boolean
  onSend?: ComposerDraft["sendAction"]
}

export function HandoffCard({ turnId, handoff, resumed, disabled, onSend }: Props) {
  const bridge = useWorkspaceBridge()
  if (resumed) return (
    <p className="flex items-center gap-1 text-xs text-muted-foreground"><Check className="size-3.5" />Continued</p>
  )
  return (
    <section className="space-y-2.5 rounded-2xl border bg-muted/40 p-3.5 text-sm wrap-anywhere">
      <h3 className="font-medium">{handoff.reason}</h3>
      <p className="whitespace-pre-wrap text-muted-foreground">{handoff.instruction}</p>
      <div className="flex flex-wrap gap-2">
        {handoff.open_desktop !== false && (
          <Button variant="outline" size="sm" disabled={disabled} onClick={() => bridge.takeOver(turnId)}>
            <Monitor />Take over desktop
          </Button>
        )}
        <Button size="sm" disabled={disabled || !onSend} onClick={() => {
          bridge.releaseControl()
          void onSend?.({ prompt: "", resume_of_turn_id: turnId })
        }}>
          I'm done, continue<ArrowRight />
        </Button>
      </div>
    </section>
  )
}
