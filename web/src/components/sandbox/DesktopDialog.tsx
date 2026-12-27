import { Minimize2, X } from "lucide-react"
import type { Sandbox } from "@/api/types"
import { Button } from "@/components/ui/button"
import { DialogClose, DialogContent } from "@/components/ui/dialog"
import { CloudControls } from "./CloudToolbar"
import { VncCanvas, type StageProps } from "./VncCanvas"

export function DesktopDialog({ state, stage }: { state: Sandbox["state"]; stage: StageProps }) {
  return (
    <DialogContent showCloseButton={false} aria-describedby={undefined}
      overlayClassName="bg-background/60 dark:bg-background/64 backdrop-blur-xs"
      className="flex h-dvh max-w-none flex-col gap-0 rounded-none border-0 p-0 shadow-none sm:max-w-none data-[state=open]:animate-none data-[state=closed]:animate-none">
      <header className="@container flex h-12 shrink-0 items-center gap-2 border-b border-border/60 px-4">
        <CloudControls state={state} vnc={stage.vnc} fullscreen />
        <DialogClose asChild>
          <Button variant="ghost" size="icon-sm" aria-label="Exit fullscreen"><Minimize2 /></Button>
        </DialogClose>
        <DialogClose asChild>
          <Button variant="ghost" size="icon-sm" aria-label="Close"><X /></Button>
        </DialogClose>
      </header>
      <div className="flex min-h-0 flex-1 items-center p-4">
        <VncCanvas {...stage} fullscreen />
      </div>
    </DialogContent>
  )
}
