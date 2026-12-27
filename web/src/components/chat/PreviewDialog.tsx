import type { ReactNode } from "react"
import { Download } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"

export function DownloadLink({ href, name }: { href: string; name?: string }) {
  return (
    <Button asChild size="icon-sm" variant="ghost">
      <a href={href} download={name ?? ""} title="Download original" aria-label="Download original"><Download /></a>
    </Button>
  )
}

interface Props {
  title: string
  close: () => void
  actions?: ReactNode
  children: ReactNode
}

export function PreviewDialog({ title, close, actions, children }: Props) {
  return (
    <Dialog open onOpenChange={open => { if (!open) close() }}>
      <DialogContent aria-describedby={undefined}
        className="flex h-[92dvh] w-[96vw] flex-col gap-0 overflow-hidden p-0 sm:max-w-[96vw]">
        <div className="flex min-h-13 shrink-0 items-center gap-2 border-b py-2 pr-12 pl-4">
          <DialogTitle className="min-w-0 flex-1 truncate text-sm" title={title}>{title}</DialogTitle>
          {actions}
        </div>
        <div className="min-h-0 flex-1 overflow-auto">{children}</div>
      </DialogContent>
    </Dialog>
  )
}
