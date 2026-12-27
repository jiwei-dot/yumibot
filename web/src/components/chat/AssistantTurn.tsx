import { lazy, memo, Suspense } from "react"
import type { Turn } from "@/api/types"
import { AgentTrace } from "./AgentTrace"
import { deriveTurnView } from "./deriveTurnView"
import { FileCards } from "./FileCards"
import { MessageActions } from "./MessageActions"

const MarkdownAnswer = memo(lazy(() => import("./MarkdownAnswer")))

interface Props {
  threadId?: string
  turn: Turn
  details: boolean
  subagents?: Turn[]
  onSelectSubagent: (turnId: string) => void
  inspecting?: boolean
}

export const AssistantTurn = memo(function AssistantTurn({
  threadId, turn, details, subagents, onSelectSubagent, inspecting,
}: Props) {
  const view = deriveTurnView(turn, details, subagents)
  const { answer, files, error, live } = view
  return (
    <article className="group space-y-3">
      {turn.prompt && <p className="mb-4 ml-auto max-h-72 w-fit max-w-[85%] overflow-y-auto rounded-xl bg-muted px-3.5 py-2.5 text-[13px] whitespace-pre-wrap wrap-anywhere">{turn.prompt}</p>}
      <AgentTrace view={view} details={details} events={turn.events}
        onSelectSubagent={onSelectSubagent} inspecting={inspecting} />
      {answer && <Suspense fallback={<p className="whitespace-pre-wrap wrap-anywhere">{answer}</p>}>
        <MarkdownAnswer text={answer} live={live} />
      </Suspense>}
      {!!files.length && <FileCards threadId={threadId} files={files} />}
      {turn.status === "canceled" ? <p className="text-sm text-muted-foreground">Stopped</p> :
        (error || turn.status === "failed") && <p role="alert" className="text-sm text-destructive">{error || "Couldn’t finish this task."}</p>}
      {!live && answer && <MessageActions answer={answer} timestamp={view.finishedAt ?? view.startedAt}
        engine={details ? turn.engine : undefined} model={details ? turn.model : undefined} />}
    </article>
  )
})
