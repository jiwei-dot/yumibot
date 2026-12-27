import { FolderOpen } from "lucide-react"
import { Sheet, SheetContent, SheetTitle } from "@/components/ui/sheet"
import { FileExplorer } from "./FileExplorer"
import { useSurfaceFocus } from "./useWorkspace"

export function FilesDrawer({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  const focus = useSurfaceFocus()
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent {...focus} side="right" aria-describedby={undefined} className="w-full gap-0 sm:max-w-[420px]">
        <SheetTitle className="flex items-center gap-2 px-4 pt-4">
          <FolderOpen className="size-4 text-muted-foreground" /> Files
        </SheetTitle>
        <FileExplorer />
      </SheetContent>
    </Sheet>
  )
}
