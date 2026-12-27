import { useEffect, useState } from "react"
import { LoaderCircle, Paperclip, X } from "lucide-react"
import { Button } from "@/components/ui/button"
import type { ComposerDraft } from "./useComposerDraft"

function Thumbnail({ file }: { file: File }) {
  const [src, setSrc] = useState<string>()
  useEffect(() => {
    if (!file.type.startsWith("image/") || !URL.createObjectURL) return
    const url = URL.createObjectURL(file)
    setSrc(url)
    return () => URL.revokeObjectURL(url)
  }, [file])
  return src ? <img src={src} alt={file.name} className="size-9 rounded-md object-cover" /> :
    <Paperclip className="mx-1 size-3.5 shrink-0 text-muted-foreground" />
}

export function AttachmentChips({ draft }: { draft: ComposerDraft }) {
  if (!draft.files.length) return null
  return (
    <div className="mb-2 flex max-h-32 flex-wrap items-center gap-1.5 overflow-y-auto">
      {draft.files.map(({ id, file, attachment }) => (
        <span key={id} className="flex max-w-full items-center gap-1.5 rounded-lg border bg-muted/70 p-1 text-xs">
          <Thumbnail file={file} />
          <span className="max-w-40 truncate">{attachment?.name ?? file.name}</span>
          {!attachment && <LoaderCircle aria-label="Uploading" className="size-3.5 shrink-0 animate-spin" />}
          <Button type="button" variant="ghost" size="icon-xs" aria-label={`Remove ${file.name}`}
            onClick={() => draft.removeFile(id)}><X /></Button>
        </span>
      ))}
    </div>
  )
}
