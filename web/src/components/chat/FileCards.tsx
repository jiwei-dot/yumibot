import { Download, FileText } from "lucide-react"
import { api } from "@/api/client"
import type { Attachment } from "@/api/types"
import { fileSize } from "@/lib/utils"

export function FileCards({ files }: { files: Attachment[] }) {
  return (
    <div className="grid gap-2 sm:grid-cols-2">
      {files.map(file => (
        <a key={file.attachment_id} download={file.name} href={api.download(file.name)}
          className="flex min-w-0 items-center gap-3 rounded-xl border p-3 text-sm transition hover:bg-muted">
          <FileText className="size-5 shrink-0 text-brand" />
          <div className="min-w-0 flex-1">
            <p className="truncate font-medium">{file.name}</p>
            <p className="text-xs text-muted-foreground">{fileSize(file.size_bytes)}</p>
          </div>
          <Download className="size-4 shrink-0 text-muted-foreground" />
        </a>
      ))}
    </div>
  )
}
