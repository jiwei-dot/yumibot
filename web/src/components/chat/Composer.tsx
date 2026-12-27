import { useRef, useState } from "react"
import { ArrowUp, LoaderCircle, Paperclip, Square, X } from "lucide-react"
import type { Attachment, Bootstrap, TurnInput } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Textarea } from "@/components/ui/textarea"
import { cn, reportError } from "@/lib/utils"

interface Props {
  config: Bootstrap
  running: boolean
  onUpload: (file: File) => Promise<Attachment>
  onSend: (input: TurnInput) => Promise<void>
  onStop: () => Promise<void>
}

export function Composer({ config, running, onUpload, onSend, onStop }: Props) {
  const [prompt, setPrompt] = useState("")
  const [model, setModel] = useState("")
  const [files, setFiles] = useState<Attachment[]>([])
  const [uploading, setUploading] = useState(0)
  const [dragging, setDragging] = useState(false)
  const [busy, setBusy] = useState(false)
  const picker = useRef<HTMLInputElement>(null)
  const models = config.policy.allow_model_selection ? config.allowed_models ?? [] : []
  const selected = models.includes(model) ? model : ""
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
    setBusy(true)
    try {
      await onSend({
        prompt: prompt.trim(),
        model: selected || undefined,
        attachment_ids: files.length ? files.map(f => f.attachment_id) : undefined,
      })
      setPrompt("")
      setFiles([])
    } catch (error) {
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
      className={cn("rounded-3xl border bg-background p-3 shadow-[0_3px_16px_#00000009] transition focus-within:border-ring/70",
        dragging && "ring-2 ring-brand")}>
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
      <Textarea value={prompt} onChange={e => setPrompt(e.target.value)} readOnly={busy && !running}
        onKeyDown={e => {
          if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing && !matchMedia("(pointer: coarse)").matches) {
            e.preventDefault()
            void submit()
          }
        }}
        aria-label="Message" placeholder="Ask Yumi to do something…" rows={2}
        className="max-h-48 min-h-16 resize-none border-0 bg-transparent px-2 shadow-none focus-visible:ring-0 md:text-base dark:bg-transparent" />
      <div className="flex items-center gap-2">
        <input hidden type="file" multiple ref={picker} onChange={e => {
          if (e.target.files) attach(e.target.files)
          e.target.value = ""
        }} />
        <Button type="button" variant="ghost" size="icon" className="rounded-full text-muted-foreground"
          aria-label="Attach files" title="Attach files" disabled={busy} onClick={() => picker.current?.click()}><Paperclip /></Button>
        {models.length > 0 ? (
          <Select value={selected ? `model:${selected}` : "auto"}
            onValueChange={value => setModel(value === "auto" ? "" : value.slice("model:".length))}>
            <SelectTrigger size="sm" aria-label="Model" className="max-w-[60%] border-0 text-muted-foreground shadow-none">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="auto">Auto</SelectItem>
              {models.map(name => <SelectItem key={name} value={`model:${name}`}>{name}</SelectItem>)}
            </SelectContent>
          </Select>
        ) : <span className="text-xs text-muted-foreground">Auto</span>}
        {running ? (
          <Button type="button" size="icon" aria-label="Stop" disabled={busy} className="ml-auto rounded-full"
            onClick={() => {
              setBusy(true)
              onStop().catch(reportError).finally(() => setBusy(false))
            }}><Square className="fill-current" /></Button>
        ) : (
          <Button type="submit" size="icon" aria-label="Send" className="ml-auto rounded-full" disabled={!canSend}>
            <ArrowUp className="size-5" />
          </Button>
        )}
      </div>
    </form>
  )
}
