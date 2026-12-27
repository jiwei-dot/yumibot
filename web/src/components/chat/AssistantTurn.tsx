import { lazy, memo, Suspense } from "react"
import { localTime } from "@/lib/usage"
import type { ProjectedError, Turn } from "@/api/types"
import { Badge } from "@/components/ui/badge"
import type { CrossCheckProps } from "./CrossCheckMenu"
import { Deliverables } from "./Deliverables"
import { HandoffCard } from "./HandoffCard"
import { UserMessage } from "./UserMessage"
import { AgentTrace } from "./AgentTrace"
import { deriveTurnView } from "./deriveTurnView"
import { FileCards } from "./FileCards"
import { MessageActions } from "./MessageActions"

const MarkdownAnswer = memo(lazy(() => import("./MarkdownAnswer")))

const recovery = new Map([
  ["quota_window_exceeded", "Check Usage & limits for the next budget release."],
  ["quota_root_exceeded", "Start a new task with a smaller request."],
  ["rate_limited", "Wait before sending another request."],
  ["concurrency_exceeded", "Wait for an active task to finish or stop it."],
  ["model_not_allowed", "Choose an allowed model or ask your administrator for access."],
  ["user_disabled", "Ask your administrator to resume your account."],
  ["capacity_unavailable", "Try again later or choose another available model."],
])

function TurnError({ error }: { error?: ProjectedError }) {
  const hint = error && recovery.get(error.code)
  const release = localTime(error?.next_release_at)
  const delay = error?.retry_after_seconds
  return (
    <div role="alert" className="space-y-1 text-sm text-destructive">
      <p>{error?.message || "Couldn’t finish this task."}</p>
      {hint && <p className="text-xs text-muted-foreground">
        {hint}
        {delay != null && delay > 0 && ` Retry after ${delay} second${delay === 1 ? "" : "s"}.`}
        {release && <> Next release <time dateTime={error?.next_release_at}>{release}</time></>}
      </p>}
    </div>
  )
}

interface Props extends CrossCheckProps {
  threadId?: string
  resumed?: boolean
  details: boolean
  subagents?: Turn[]
  onSelectSubagent: (turnId: string) => void
  inspecting?: boolean
}

export const AssistantTurn = memo(function AssistantTurn({
  threadId, turn, details, subagents, onSelectSubagent, inspecting, resumed, disabled, onSend, providers,
}: Props) {
  const view = deriveTurnView(turn, details, subagents)
  const { answer, files, error, live } = view
  return (
    <article className="group space-y-3">
      <UserMessage turn={turn} threadId={threadId} />
      {turn.review_of_turn_id && <Badge variant="secondary">Cross-check</Badge>}
      <AgentTrace view={view} details={details} events={turn.events}
        onSelectSubagent={onSelectSubagent} inspecting={inspecting} />
      {answer && <Suspense fallback={<p className="whitespace-pre-wrap wrap-anywhere">{answer}</p>}>
        <MarkdownAnswer text={answer} live={live} />
      </Suspense>}
      {!!view.deliverables.length && <Deliverables files={view.deliverables} />}
      {turn.status === "waiting_for_user" && view.handoff && (
        <HandoffCard turnId={turn.turn_id} handoff={view.handoff} resumed={resumed} disabled={disabled} onSend={onSend} />
      )}
      {!!files.length && <FileCards threadId={threadId} files={files} />}
      {turn.status === "canceled" ? <p className="text-sm text-muted-foreground">Stopped</p> :
        (error || turn.status === "failed") && <TurnError error={error} />}
      {!live && (answer || turn.status === "succeeded") && <MessageActions
        turn={turn} providers={providers} disabled={disabled} onSend={onSend} answer={answer} timestamp={view.finishedAt ?? view.startedAt}
        engine={details ? turn.engine : undefined} model={details ? turn.model : undefined} />}
    </article>
  )
})
