import { Moon, Power, RefreshCw } from "lucide-react"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"
import type { Vnc } from "./useVnc"

export interface StageProps {
  vnc: Vnc
  running: boolean
  busy?: "wake" | "reset"
  wake: () => void
}

function StageStatus({ vnc, running, busy, wake }: StageProps) {
  if (busy) return busy === "reset" ? "Resetting…" : "Waking…"
  if (!running) return (
    <>
      <Moon className="size-5" />
      <Button variant="outline" size="sm" onClick={wake}><Power /> Wake</Button>
    </>
  )
  if (vnc.connection === "disconnected") return (
    <>
      Desktop disconnected
      <Button variant="outline" size="sm" onClick={vnc.reconnect}><RefreshCw /> Reconnect</Button>
    </>
  )
  return "Connecting…"
}

export function VncCanvas({ fullscreen, ...stage }: StageProps & { fullscreen?: boolean }) {
  const { vnc, running, busy } = stage
  return (
    <div data-slot="desktop-stage" className={cn(
      "relative mx-auto aspect-video w-full overflow-hidden rounded-xl bg-muted ring-1 ring-border/60",
      fullscreen ? "max-w-[calc((100dvh-5rem)*16/9)]" : "max-h-[45dvh] max-w-[80dvh]",
    )}>
      <div ref={fullscreen ? vnc.dialogHost : vnc.previewHost} className="absolute inset-0" />
      {(busy || !running || vnc.connection !== "connected") && (
        <div role="status" className="absolute inset-0 flex flex-col items-center justify-center gap-2 bg-muted text-sm text-muted-foreground">
          <StageStatus {...stage} />
        </div>
      )}
    </div>
  )
}
