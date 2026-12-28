import { useState } from "react"
import { Download, File, FileCode, FileText, Film, Globe, Image, Music, NotebookText } from "lucide-react"
import { api } from "@/api/client"
import type { ProjectedDeliverable } from "@/api/types"
import { useWorkspaceBridge } from "@/components/layout/WorkspaceBridge"
import { FilePreview } from "@/components/sandbox/FilePreview"
import { Button } from "@/components/ui/button"
import { fileSize } from "@/lib/utils"

const icons = {
  audio: Music, code: FileCode, file: File, html: Globe,
  image: Image, markdown: NotebookText, pdf: FileText, video: Film,
}

export function Deliverables({ files }: { files: ProjectedDeliverable[] }) {
  const { activeWorkspace } = useWorkspaceBridge()
  const [preview, setPreview] = useState<string>()
  return (
    <div aria-label="Deliverables" role="group" className="flex flex-wrap gap-2">
      {files.map(file => {
        const Icon = icons[file.kind] ?? File
        const path = file.path.replace(/^\/workspace\//, "")
        return (
          <div key={path} className="flex w-60 max-w-full items-center rounded-xl border bg-card pr-1 shadow-xs">
            <Button variant="ghost" className="h-auto min-w-0 flex-1 justify-start rounded-xl px-2 py-2 text-left sm:h-auto"
              aria-label={`Preview ${file.name}`} title={path} onClick={() => setPreview(path)}>
              <span className="grid size-8 shrink-0 place-items-center rounded-lg bg-muted text-brand"><Icon /></span>
              <span className="min-w-0">
                <span className="block truncate text-xs">{file.name}</span>
                <span className="block text-xs font-normal text-muted-foreground">{fileSize(file.size_bytes)}</span>
              </span>
            </Button>
            <Button asChild variant="ghost" size="icon-sm" className="text-muted-foreground">
              <a href={api.download(path, activeWorkspace)} download={file.name} aria-label={`Download ${file.name}`}><Download /></a>
            </Button>
          </div>
        )
      })}
      {preview && <FilePreview workspace={activeWorkspace} path={preview} close={() => setPreview(undefined)} />}
    </div>
  )
}
