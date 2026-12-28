import { Download, FileText } from "lucide-react"
import { api } from "@/api/client"
import type { Attachment } from "@/api/types"
import { useWorkspaceBridge } from "@/components/layout/WorkspaceBridge"
import { previewKind } from "@/components/sandbox/fileTypes"
import { fileSize } from "@/lib/utils"
import { ImagePreview } from "./ImagePreview"

export function FileCards({ files, threadId }: { files: Attachment[]; threadId?: string }) {
  const { activeWorkspace } = useWorkspaceBridge()
  return (
    <div className="grid gap-2 sm:grid-cols-2">
      {files.map(file => {
        const href = threadId ? api.attachmentDownload(threadId, file.attachment_id) : api.download(file.name, activeWorkspace)
        return (
          <div key={file.attachment_id} className="min-w-0 rounded-xl border">
            {threadId && previewKind(file.name) === "image" && (
              <div className="flex justify-center px-2">
                <ImagePreview src={api.attachmentPreview(threadId, file.attachment_id)} alt={file.name}
                  downloadUrl={href} className="max-h-40" />
              </div>
            )}
            <a download={file.name} href={href}
              className="flex min-w-0 items-center gap-3 rounded-xl p-3 text-sm transition hover:bg-muted">
              <FileText className="size-5 shrink-0 text-brand" />
              <div className="min-w-0 flex-1">
                <p className="truncate font-medium">{file.name}</p>
                <p className="text-xs text-muted-foreground">{fileSize(file.size_bytes)}</p>
              </div>
              <Download className="size-4 shrink-0 text-muted-foreground" />
            </a>
          </div>
        )
      })}
    </div>
  )
}
