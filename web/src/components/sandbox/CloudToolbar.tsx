import { useRef, useState } from "react"
import { Eye, Maximize2, MoreHorizontal, MousePointer2, RefreshCw, RotateCcw, X } from "lucide-react"
import type { Sandbox } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Confirm } from "@/components/ui/confirm"
import { DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { cn } from "@/lib/utils"
import type { Vnc } from "./useVnc"

interface Controls {
  state: Sandbox["state"]
  vnc: Vnc
}

const labels = { running: "Running", paused: "Paused", stopped: "Stopped" }

export function CloudControls({ state, vnc, fullscreen }: Controls & { fullscreen?: boolean }) {
  const Title = fullscreen ? DialogTitle : "h2"
  const { interactive } = vnc
  const label = interactive ? "Controlling" : "View only"
  return (
    <>
      <Title className="truncate text-sm font-medium">Cloud computer</Title>
      <span className="flex shrink-0 items-center gap-1.5 text-xs text-muted-foreground">
        <span className={cn("size-1.5 rounded-full", state === "running" ? "bg-emerald-500" : "bg-muted-foreground")} />
        {labels[state]}
      </span>
      <Button className="ml-auto" variant={interactive ? "secondary" : "ghost"} size="sm"
        disabled={vnc.connection !== "connected"} aria-pressed={interactive} aria-label={label} title={label}
        onClick={() => vnc.control(!interactive)}>
        {interactive ? <MousePointer2 /> : <Eye />}
        <span className="hidden @min-[430px]:inline">{label}</span>
      </Button>
    </>
  )
}

interface Props extends Controls {
  busy: boolean
  reset: () => Promise<void>
  close: () => void
}

export function CloudToolbar({ state, vnc, busy, reset, close }: Props) {
  const [confirm, setConfirm] = useState(false)
  const menu = useRef<HTMLButtonElement>(null)
  return (
    <header className="@container flex h-12 shrink-0 items-center gap-2 border-b border-border/60 px-3">
      <CloudControls state={state} vnc={vnc} />
      <DialogTrigger asChild>
        <Button variant="ghost" size="icon-sm" aria-label="Expand desktop" disabled={state !== "running" || busy}>
          <Maximize2 />
        </Button>
      </DialogTrigger>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button ref={menu} variant="ghost" size="icon-sm" aria-label="Computer actions" disabled={busy}>
            <MoreHorizontal />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" onCloseAutoFocus={event => { if (confirm) event.preventDefault() }}>
          {state === "running" && <DropdownMenuItem onSelect={vnc.reconnect}><RefreshCw /> Reconnect</DropdownMenuItem>}
          <DropdownMenuItem variant="destructive" onSelect={() => setConfirm(true)}>
            <RotateCcw /> Reset computer
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      <Confirm open={confirm} onOpenChange={setConfirm} returnFocus={menu} title="Reset your computer?"
        description="Active work will be interrupted. Download anything you need to keep first."
        action="Reset" onConfirm={reset} />
      <Button variant="ghost" size="icon-sm" aria-label="Close computer" onClick={close}><X /></Button>
    </header>
  )
}
