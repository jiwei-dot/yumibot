import { lazy, Suspense, useEffect, useRef, useState } from "react"
import { ArrowLeft, Check, Copy } from "lucide-react"
import type { Turn } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { reportError } from "@/lib/utils"
import { AgentTrace, Elapsed, seconds } from "./AgentTrace"
import { deriveTurnView, type TurnView } from "./deriveTurnView"
import { FileCards } from "./FileCards"
import { subagentInfo } from "./SubagentRow"

const MarkdownAnswer = lazy(() => import("./MarkdownAnswer"))

interface Props {
  threadId?: string
  turn: Turn
  subagents?: Turn[]
  triggerId: string
  onClose: () => void
  onBack?: () => void
  onSelectSubagent: (turnId: string) => void
}

function SectionTitle({ title, text }: { title: string; text: string }) {
  const [copied, setCopied] = useState(false)
  const timer = useRef<number>(undefined)
  useEffect(() => () => window.clearTimeout(timer.current), [])
  const Icon = copied ? Check : Copy
  async function copy() {
    try {
      await navigator.clipboard.writeText(text)
      setCopied(true)
      window.clearTimeout(timer.current)
      timer.current = window.setTimeout(() => setCopied(false), 1500)
    } catch {
      reportError(new Error(`Couldn’t copy the ${title.toLowerCase()}.`))
    }
  }
  return (
    <div className="flex items-center justify-between text-sm text-muted-foreground">
      <h3>{title}</h3>
      {text && <Button variant="ghost" size="icon-xs" onClick={copy}
        aria-label={copied ? "Copied" : `Copy ${title.toLowerCase()}`}>
        <Icon className="size-3.5" />
      </Button>}
    </div>
  )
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
        <div key={turn.turn_id} className="min-h-0 flex-1 space-y-5 overflow-y-auto px-5 py-4">
          {turn.prompt && <section className="space-y-1.5">
            <SectionTitle title="Task" text={turn.prompt} />
            <p className="rounded-xl border border-border/60 bg-muted/25 px-3.5 py-2.5 text-sm whitespace-pre-wrap wrap-anywhere text-foreground/90">{turn.prompt}</p>
          </section>}
          <AgentTrace inline details view={view} events={turn.events} onSelectSubagent={onSelectSubagent} />
          {(view.answer || view.live) && <section className="space-y-1.5">
            <SectionTitle title="Response" text={view.answer} />
            {view.answer ? <Suspense fallback={<p className="whitespace-pre-wrap wrap-anywhere">{view.answer}</p>}>
              <MarkdownAnswer text={view.answer} live={view.live} />
            </Suspense> : <p role="status" className="shimmer w-fit text-sm">Working…</p>}
          </section>}
          {!!view.files.length && <FileCards threadId={threadId} files={view.files} />}
          {(view.error || turn.status === "failed") && (
            <p role="alert" className="rounded-xl border border-destructive/30 bg-destructive/5 p-3 text-sm whitespace-pre-wrap wrap-anywhere text-destructive">
              {view.error || "Couldn’t finish this task."}
            </p>
          )}
        </div>
      </SheetContent>
    </Sheet>
  )
}
