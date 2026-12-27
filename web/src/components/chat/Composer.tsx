import { useRef, useState } from "react"
import { ArrowUp, LoaderCircle, Paperclip, Square, X } from "lucide-react"
import type { Attachment, Bootstrap, TurnInput } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/textarea"
import { cn, reportError } from "@/lib/utils"
import { ComposerModelPicker } from "./ComposerModelPicker"
import { QuotaIndicator } from "./QuotaIndicator"
import { useModelSelection } from "./useModelSelection"

interface Props {
  openUsage: (trigger: HTMLElement) => void
  openProviders: (trigger: HTMLElement) => void
  config: Bootstrap
  running: boolean
  onUpload: (file: File) => Promise<Attachment>
  onSend: (input: TurnInput) => Promise<void>
  onStop: () => Promise<void>
}

export function Composer({ config, running, onUpload, onSend, onStop, openProviders, openUsage }: Props) {
  const [prompt, setPrompt] = useState("")
  const selection = useModelSelection(config)
  const [files, setFiles] = useState<Attachment[]>([])
  const [uploading, setUploading] = useState(0)
  const [dragging, setDragging] = useState(false)
  const [busy, setBusy] = useState(false)
  const picker = useRef<HTMLInputElement>(null)
  const canSend = !busy && !running && !uploading && !!prompt.trim()

  function attach(list: FileList) {
    for (const file of list) {
      setUploading(count => count + 1)
      onUpload(file).then(item => setFiles(prev => [...prev, item]))
        .catch(reportError).finally(() => setUploading(count => count - 1))
    }
  }

  async function submit() {
    if (!canSend) return
    const draft = prompt
    const attached = files
    setPrompt("")
    setFiles([])
    setBusy(true)
    try {
      await onSend({
        prompt: draft.trim(),
        ...(selection.selected && { model: selection.selected.key }),
        ...(selection.effort && { effort: selection.effort }),
        ...(attached.length && { attachment_ids: attached.map(f => f.attachment_id) }),
      })
    } catch (error) {
      setPrompt(prev => prev || draft)
      setFiles(prev => prev.length ? prev : attached)
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  return (
    <form onSubmit={e => { e.preventDefault(); void submit() }}
      onDragOver={e => { e.preventDefault(); setDragging(true) }}
      onDragLeave={e => { if (!(e.relatedTarget instanceof Node) || !e.currentTarget.contains(e.relatedTarget)) setDragging(false) }}
      onDrop={e => { e.preventDefault(); setDragging(false); if (!busy) attach(e.dataTransfer.files) }}
      className={cn(
        "rounded-3xl border border-border/80 bg-card/60 px-3.5 py-2.5 backdrop-blur-2xl backdrop-saturate-200 dark:bg-card/55",
        "shadow-xl shadow-foreground/8 ring-1 ring-inset transition focus-within:border-ring/70 dark:shadow-foreground/15",
        dragging ? "ring-2 ring-brand" : "ring-background/85 dark:ring-foreground/12",
      )}>
      {(!!files.length || !!uploading) && (
        <div className="mb-2 flex flex-wrap items-center gap-2">
          {files.map(file => (
            <span key={file.attachment_id} className="flex max-w-full items-center gap-1 rounded-lg bg-muted py-1 pr-1 pl-3 text-xs">
              <span className="truncate">{file.name}</span>
              <Button type="button" variant="ghost" size="icon-xs" aria-label={`Remove ${file.name}`} disabled={busy}
                onClick={() => setFiles(prev => prev.filter(item => item !== file))}><X /></Button>
            </span>
          ))}
          {!!uploading && <LoaderCircle aria-label="Uploading" className="size-4 animate-spin" />}
        </div>
      )}
      <Textarea value={prompt} onChange={e => setPrompt(e.target.value)}
        onKeyDown={e => {
          if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing && !matchMedia("(pointer: coarse)").matches) {
            e.preventDefault()
            void submit()
          }
        }}
        aria-label="Message" placeholder="Ask Yumi to do something…" rows={2}
        className="max-h-48 min-h-14 resize-none border-0 bg-transparent px-1 shadow-none focus-visible:ring-0 md:text-[13px] dark:bg-transparent" />
      <div className="flex flex-wrap items-center gap-2">
        <input hidden type="file" multiple ref={picker} onChange={e => {
          if (e.target.files) attach(e.target.files)
          e.target.value = ""
        }} />
        <Button type="button" variant="ghost" size="icon-sm" className="-ml-1.5 rounded-full text-muted-foreground"
          aria-label="Attach files" title="Attach files" disabled={busy} onClick={() => picker.current?.click()}><Paperclip /></Button>
        {config.policy.allow_model_selection && <ComposerModelPicker selection={selection}
          openProviders={config.user.role === "admin" ? openProviders : undefined} />}
        {openUsage && <QuotaIndicator openUsage={openUsage} running={running || busy} />}
        {running ? (
          <Button type="button" size="icon-sm" aria-label="Stop" disabled={busy} className="ml-auto rounded-full"
            onClick={() => {
              setBusy(true)
              onStop().catch(reportError).finally(() => setBusy(false))
            }}><Square className="fill-current" /></Button>
        ) : (
          <Button type="submit" size="icon-sm" aria-label="Send" className="ml-auto rounded-full" disabled={!canSend}>
            <ArrowUp className="size-4" />
          </Button>
        )}
      </div>
    </form>
  )
}
