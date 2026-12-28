import { useRef, useState } from "react"
import { Eye, MoreHorizontal, MousePointer2, PictureInPicture2, RefreshCw, RotateCcw, Scissors, X } from "lucide-react"
import type { Sandbox } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Confirm } from "@/components/ui/confirm"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import type { Vnc } from "./useVnc"

export interface DockActions {
  state: Sandbox["state"]
  reset: () => Promise<void>
  minimize: () => void
  exit: () => void
}

type Props = DockActions & { vnc: Vnc; busy: boolean; snip: () => void }

export function DesktopDock({ state, vnc, busy, snip, reset, minimize, exit }: Props) {
  const [confirm, setConfirm] = useState(false)
  const menu = useRef<HTMLButtonElement>(null)
  const connected = vnc.connection === "connected"
  const label = vnc.interactive ? "View Only" : "Take Control"
  return (
    <header className="absolute top-3 left-1/2 flex -translate-x-1/2 items-center gap-0.5 rounded-2xl border border-border/90 bg-card/95 p-1 shadow-lg sm:gap-1">
      <span className="hidden px-2 text-xs text-muted-foreground capitalize sm:inline">{state}</span>
      <Button variant={vnc.interactive ? "default" : "ghost"} size="sm" aria-label={label}
        disabled={!connected} aria-pressed={vnc.interactive} onClick={() => vnc.control(!vnc.interactive)}>
        {vnc.interactive ? <Eye /> : <MousePointer2 />}<span className="hidden min-[380px]:inline">{label}</span>
      </Button>
      <Button variant="ghost" size="sm" aria-label="Snip" title="Snip" disabled={!connected} onClick={snip}>
        <Scissors /><span className="hidden sm:inline">Snip</span>
      </Button>
      <Button variant="ghost" size="icon-sm" aria-label="Reconnect" title="Reconnect"
        disabled={busy || state !== "running"} onClick={vnc.reconnect}><RefreshCw /></Button>
      <span className="mx-1 h-4 w-px bg-border" />
      <Button variant="ghost" size="icon-sm" aria-label="PiP" title="Picture in picture" onClick={minimize}>
        <PictureInPicture2 />
      </Button>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button ref={menu} variant="ghost" size="icon-sm" aria-label="Computer actions" disabled={busy}>
            <MoreHorizontal />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" onCloseAutoFocus={event => { if (confirm) event.preventDefault() }}>
          <DropdownMenuItem variant="destructive" onSelect={() => setConfirm(true)}>
            <RotateCcw /> Reset computer
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      <Confirm open={confirm} onOpenChange={setConfirm} returnFocus={menu} title="Reset your computer?"
        description="Reset closes apps and discards unsaved changes. Files saved in Workspace are kept. Finish any active tasks first."
        action="Reset" onConfirm={reset} />
      <Button variant="ghost" size="icon-sm" aria-label="Exit desktop" title="Exit desktop" onClick={exit}><X /></Button>
    </header>
  )
}
