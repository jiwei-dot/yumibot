import { useLayoutEffect, useRef } from "react"
import type { Turn } from "@/api/types"
import { Badge } from "@/components/ui/badge"
import { deriveTurnView } from "./deriveTurnView"
import { HandoffCard } from "./HandoffCard"
import { UserMessage } from "./UserMessage"
import type { ComposerDraft } from "./useComposerDraft"

interface Props {
  roots: Turn[]
  resumed: Set<string>
  threadId?: string
  disabled: boolean
  onSend: ComposerDraft["sendAction"]
}

export function MiniConversation({ roots, resumed, threadId, disabled, onSend }: Props) {
  const viewport = useRef<HTMLDivElement>(null)
  const content = useRef<HTMLDivElement>(null)
  const sticky = useRef(true)
  useLayoutEffect(() => {
    const el = viewport.current!
    const follow = () => { if (sticky.current) el.scrollTop = el.scrollHeight }
    follow()
    const observer = new ResizeObserver(follow)
    observer.observe(content.current!)
    observer.observe(el)
    return () => observer.disconnect()
  }, [])
  return (
    <div ref={viewport} className="mb-2 max-h-[min(40dvh,22rem)] overflow-y-auto overscroll-contain border-b"
      onScroll={({ currentTarget: el }) => { sticky.current = el.scrollHeight - el.scrollTop - el.clientHeight < 48 }}>
      <div ref={content} className="space-y-4 px-1 py-2 text-sm">
        {!roots.length && <p className="text-center text-xs text-muted-foreground">Your messages will appear here.</p>}
        {roots.slice(-6).map(turn => {
          const { answer, handoff, error } = deriveTurnView(turn, false)
          return (
            <div key={turn.turn_id} className="space-y-2">
              <UserMessage turn={turn} threadId={threadId} />
              {turn.review_of_turn_id && <Badge variant="secondary">Cross-check</Badge>}
              {answer && <p className="whitespace-pre-wrap wrap-anywhere">{answer}</p>}
              {turn.status === "waiting_for_user" && handoff && (
                <HandoffCard turnId={turn.turn_id} handoff={handoff} resumed={resumed.has(turn.turn_id)}
                  disabled={disabled} onSend={onSend} />
              )}
              {error && <p className="text-destructive">{error.message}</p>}
            </div>
          )
        })}
      </div>
    </div>
  )
}
