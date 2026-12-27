import { X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { DialogClose, DialogTitle } from "@/components/ui/dialog"

export function SettingsBreadcrumb({ active }: { active: string }) {
  return (
    <header data-slot="settings-header" className="flex h-12 shrink-0 items-center gap-2 border-b border-border/60 ps-5 pe-3">
      <DialogTitle className="truncate text-sm font-medium">
        <span className="text-muted-foreground">Settings</span>
        <span className="mx-2 text-muted-foreground/60">/</span>{active}
      </DialogTitle>
      <DialogClose asChild>
        <Button variant="ghost" size="icon-sm" aria-label="Close settings" className="ms-auto text-muted-foreground"><X /></Button>
      </DialogClose>
    </header>
  )
}
