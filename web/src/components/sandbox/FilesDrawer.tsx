import { FolderOpen } from "lucide-react"
import type { WorkspaceRef } from "@/api/types"
import { workspaceLabel } from "@/components/chat/workspaces"
import { Badge } from "@/components/ui/badge"
import { Sheet, SheetContent, SheetTitle } from "@/components/ui/sheet"
import { FileExplorer } from "./FileExplorer"
import { useSurfaceFocus } from "./useWorkspace"

interface Props {
  open: boolean
  onOpenChange: (open: boolean) => void
  workspace?: WorkspaceRef
}

export function FilesDrawer({ open, onOpenChange, workspace }: Props) {
  const focus = useSurfaceFocus()
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent {...focus} side="right" aria-describedby={undefined} className="w-full gap-0 sm:max-w-[420px]">
        <SheetTitle className="flex items-center gap-2 px-4 pt-4">
          <FolderOpen className="size-4 text-muted-foreground" /> Files
        </SheetTitle>
        {(workspace?.kind === "local" || workspace?.kind === "cloud") && (
          <div className="mt-2 flex items-center gap-2 px-4 text-xs text-muted-foreground">
            <span className="truncate" title={workspaceLabel(workspace)}>{workspaceLabel(workspace)}</span>
            {workspace.kind === "local" && workspace.access_mode &&
              <Badge variant="outline">{workspace.access_mode === "read_write" ? "RW" : "RO"}</Badge>}
          </div>
        )}
        <FileExplorer workspace={workspace} />
      </SheetContent>
    </Sheet>
  )
}
