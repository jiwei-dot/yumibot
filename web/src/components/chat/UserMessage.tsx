import { Download, FileText } from "lucide-react"
import { api } from "@/api/client"
import type { Turn } from "@/api/types"
import { previewKind } from "@/components/sandbox/fileTypes"
import { ImagePreview } from "./ImagePreview"

export function UserMessage({ turn, threadId = turn.thread_id }: { turn: Turn; threadId?: string }) {
  if (!turn.prompt && !turn.attachments?.length) return null
  return (
    <>
      {!!turn.attachments?.length && (
        <div className="ml-auto flex max-w-[85%] flex-wrap items-center justify-end gap-2">
          {turn.attachments.map(({ attachment_id, name }) => {
            if (!threadId) return <span key={attachment_id} className="truncate text-xs">{name}</span>
            const href = api.attachmentDownload(threadId, attachment_id)
            return previewKind(name) === "image" ? (
              <ImagePreview key={attachment_id} src={api.attachmentPreview(threadId, attachment_id)} alt={name}
                downloadUrl={href} className="max-h-32 max-w-44" />
            ) : (
              <a key={attachment_id} href={href} download={name} aria-label={`Download ${name}`}
                className="flex max-w-full items-center gap-2 rounded-full border bg-card px-3 py-2 text-xs hover:bg-muted">
                <FileText className="size-4 shrink-0 text-brand" />
                <span className="truncate">{name}</span>
                <Download className="size-3.5 shrink-0 text-muted-foreground" />
              </a>
            )
          })}
        </div>
      )}
      {turn.prompt && <p className="mb-4 ml-auto max-h-72 w-fit max-w-[85%] overflow-y-auto rounded-xl bg-muted px-3.5 py-2.5 text-[13px] whitespace-pre-wrap wrap-anywhere">{turn.prompt}</p>}
    </>
  )
}
