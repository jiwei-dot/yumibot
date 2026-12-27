import { lazy, memo, Suspense, useLayoutEffect, useRef, useState } from "react"
import { ArrowDown, LoaderCircle, Orbit } from "lucide-react"
import { active } from "@/api/events"
import type { Bootstrap, Thread, Turn } from "@/api/types"
import { Button } from "@/components/ui/button"
import { AgentTrace } from "./AgentTrace"
import { Composer } from "./Composer"
import { FileCards } from "./FileCards"
import { useConversation } from "./useConversation"

const MarkdownAnswer = lazy(() => import("./MarkdownAnswer"))

const Message = memo(function Message({ turn, details }: { turn: Turn; details: boolean }) {
  const events = turn.events ?? []
  const answer = events.filter(e => e.kind === "answer").map(e => e.text).join("")
  const files = events.flatMap(e => e.kind === "file" && e.file ? [e.file] : [])
  const error = turn.error?.message || events.findLast(e => e.kind === "error")?.text

  return (
    <article className="space-y-3">
      {turn.prompt && <p className="mb-4 ml-auto w-fit max-w-[85%] rounded-xl bg-muted px-3.5 py-2.5 text-[13px] whitespace-pre-wrap [overflow-wrap:anywhere]">{turn.prompt}</p>}
      <AgentTrace turn={turn} details={details} />
      {answer && <Suspense fallback={<p className="whitespace-pre-wrap">{answer}</p>}>
        <MarkdownAnswer text={answer} live={active(turn.status)} />
      </Suspense>}
      {!!files.length && <FileCards files={files} />}
      {turn.status === "canceled" ? <p className="text-sm text-muted-foreground">Stopped</p> :
        (error || turn.status === "failed") && <p role="alert" className="text-sm text-destructive">{error || "Couldn’t finish this task."}</p>}
    </article>
  )
})

interface Props {
  config: Bootstrap
  id?: string
  openProviders: (trigger: HTMLElement) => void
  onCreated: (thread: Thread) => void
}

export function ChatThread({ config, id, onCreated, openProviders }: Props) {
  const chat = useConversation(id, onCreated)
  const viewport = useRef<HTMLDivElement>(null)
  const content = useRef<HTMLDivElement>(null)
  const sticky = useRef(true)
  const [away, setAway] = useState(false)

  function scrollDown() {
    const el = viewport.current
    if (el) el.scrollTop = el.scrollHeight
  }

  useLayoutEffect(() => {
    const observer = new ResizeObserver(() => { if (sticky.current) scrollDown() })
    observer.observe(content.current!)
    observer.observe(viewport.current!)
    return () => observer.disconnect()
  }, [])

  const empty = !chat.turns.length && !chat.loading && !chat.failed
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div ref={viewport} className="min-h-0 flex-1 overflow-y-auto" onScroll={e => {
        const el = e.currentTarget
        sticky.current = el.scrollHeight - el.scrollTop - el.clientHeight < 64
        setAway(!sticky.current)
      }}>
        <div ref={content} className="mx-auto flex min-h-full max-w-3xl flex-col gap-7 px-5 py-6 sm:px-8">
          {chat.loading && <LoaderCircle aria-label="Loading chat" className="m-auto size-5 animate-spin text-muted-foreground" />}
          {chat.failed && <Button className="mx-auto" variant="outline" onClick={chat.refresh}>Reload chat</Button>}
          {chat.turns.map(turn => <Message key={turn.turn_id} turn={turn} details={config.policy.show_execution_details} />)}
          {empty && (
            <div className="mt-auto text-center">
              <Orbit className="mx-auto mb-3 size-8 text-brand" strokeWidth={1.5} />
              <h1 className="text-xl font-semibold tracking-tight">What can I help with?</h1>
              <p className="mt-1.5 text-xs text-muted-foreground">Research a topic, edit a file, or use your cloud computer.</p>
            </div>
          )}
        </div>
      </div>
      <div className="relative mx-auto w-full max-w-3xl px-4 pb-6 sm:px-8">
        {away && <Button variant="outline" size="icon-sm" className="absolute -top-12 left-1/2 -translate-x-1/2 rounded-full shadow-sm"
          aria-label="Jump to latest" onClick={scrollDown}><ArrowDown /></Button>}
        {chat.offline && <p role="status" className="mb-2 text-center text-xs text-muted-foreground">Reconnecting…</p>}
        {!chat.loading && <Composer config={config} openProviders={openProviders} running={!!chat.running} onUpload={chat.upload}
          onStop={chat.stop} onSend={async input => {
            await chat.send(input)
            sticky.current = true
            scrollDown()
          }} />}
      </div>
      {empty && <div className="flex-1" />}
    </div>
  )
}
