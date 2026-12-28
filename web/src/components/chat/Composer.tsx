import { useRef, useState, type ReactNode } from "react"
import { ArrowUp, Paperclip, Square } from "lucide-react"
import type { Bootstrap, WorkspaceRef } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/textarea"
import { cn } from "@/lib/utils"
import { AttachmentChips } from "./AttachmentChips"
import { ComposerModelPicker } from "./ComposerModelPicker"
import { QuotaIndicator } from "./QuotaIndicator"
import { useComposerDraft, type ComposerDraft, type DraftOptions } from "./useComposerDraft"
import { WorkspacePicker } from "./WorkspacePicker"

interface Props {
  chooseWorkspace?: (workspace: WorkspaceRef) => void
  openUsage: (trigger: HTMLElement) => void
  openProviders: (trigger: HTMLElement) => void
  config: Bootstrap
}

export function Composer(props: Props & ({ draft: ComposerDraft } | DraftOptions)) {
  if (!("draft" in props)) return <StandaloneComposer {...props} />
  const { config, draft, openProviders, openUsage } = props
  return (
    <DraftForm draft={draft}>
      {config.policy.allow_model_selection && <ComposerModelPicker selection={draft.selection}
        openProviders={config.user.role === "admin" ? openProviders : undefined} />}
      <WorkspacePicker value={draft.workspace} choose={props.chooseWorkspace} />
      {openUsage && <QuotaIndicator openUsage={openUsage} running={draft.running || draft.busy} />}
    </DraftForm>
  )
}

function StandaloneComposer(props: Props & DraftOptions) {
  const draft = useComposerDraft(props)
  return <Composer {...props} draft={draft} />
}

interface FormProps {
  draft: ComposerDraft
  compact?: boolean
  onInteraction?: (state: "idle" | "focused" | "typing") => void
  children?: ReactNode
}

export function DraftForm({ draft, compact, onInteraction, children }: FormProps) {
  const [dragging, setDragging] = useState(false)
  const picker = useRef<HTMLInputElement>(null)
  return (
    <form onSubmit={e => { e.preventDefault(); draft.submit() }}
      onDragOver={e => { e.preventDefault(); setDragging(true) }}
      onDragLeave={e => { if (!(e.relatedTarget instanceof Node) || !e.currentTarget.contains(e.relatedTarget)) setDragging(false) }}
      onDrop={e => { e.preventDefault(); setDragging(false); draft.attachFiles(e.dataTransfer.files) }}
      className={cn(
        compact
          ? [
              "mt-1 rounded-2xl bg-muted/55 px-1.5 py-1 ring-1 ring-inset ring-border/60 motion-safe:transition",
              "focus-within:bg-muted/25 focus-within:ring-ring/50 dark:focus-within:bg-muted/80",
            ]
          : [
              "rounded-3xl border border-border/80 bg-card/60 px-3.5 py-2.5 backdrop-blur-2xl backdrop-saturate-200 dark:bg-card/55",
              "shadow-xl shadow-foreground/8 ring-1 ring-inset ring-background/85 transition focus-within:border-ring/70 dark:shadow-foreground/15 dark:ring-foreground/12",
            ],
        dragging && "ring-2 ring-brand dark:ring-brand",
      )}>
      <AttachmentChips draft={draft} />
      <div className={cn("flex items-center gap-2", !compact && "flex-wrap")}>
        <Textarea value={draft.prompt} onFocus={() => onInteraction?.("focused")} onBlur={() => onInteraction?.("idle")}
          onChange={e => { draft.setPrompt(e.target.value); onInteraction?.("typing") }}
          onPaste={e => { draft.onPaste(e); if (e.defaultPrevented) onInteraction?.("typing") }}
          onKeyDown={e => {
            if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing && !matchMedia("(pointer: coarse)").matches) {
              e.preventDefault()
              draft.submit()
            }
          }}
          aria-label={compact ? "Copilot message" : "Message"} placeholder="Ask Yumi to do something…" rows={compact ? 1 : 2}
          className={cn("resize-none border-0 bg-transparent px-1 shadow-none focus-visible:ring-0 md:text-[13px] dark:bg-transparent",
            compact ? "max-h-24 min-h-8 min-w-0 flex-1" : "max-h-48 min-h-14")} />
        <input hidden type="file" multiple ref={picker} onChange={e => {
          if (e.target.files) draft.attachFiles(e.target.files)
          e.target.value = ""
        }} />
        <Button type="button" variant="ghost" size="icon-sm" aria-label="Attach files" title="Attach files"
          className={cn("rounded-full text-muted-foreground", compact ? "order-first" : "-ml-1.5")}
          onClick={() => picker.current?.click()}><Paperclip /></Button>
        {children}
        {draft.running ? (
          <Button type="button" size="icon-sm" aria-label="Stop" disabled={draft.busy} className="ml-auto rounded-full"
            onClick={draft.stop}><Square className="fill-current" /></Button>
        ) : (
          <Button type="submit" size="icon-sm" aria-label="Send" disabled={!draft.canSend}
            className={cn("ml-auto rounded-full", compact && "motion-safe:active:scale-95 motion-reduce:transition-none")}>
            <ArrowUp className="size-4" />
          </Button>
        )}
      </div>
    </form>
  )
}
