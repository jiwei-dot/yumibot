import { Moon, Power, RefreshCw } from "lucide-react"
import { Button } from "@/components/ui/button"
import type { Vnc } from "./useVnc"

export interface StageProps {
  onHumanInput?: () => void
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

export function VncCanvas(stage: StageProps) {
  const { vnc, running, busy } = stage
  const takeover = vnc.interactive ? stage.onHumanInput : undefined
  return (
    <div data-slot="desktop-stage" className="absolute inset-0 overflow-hidden bg-muted">
      <div ref={vnc.setHost} data-slot="vnc-canvas"
        onPointerDownCapture={takeover} onMouseDownCapture={takeover} onWheelCapture={takeover} onKeyDownCapture={takeover}
        className="absolute inset-0 [&_canvas]:outline-none [&_div]:outline-none" inert={!vnc.interactive} />
      {(busy || !running || vnc.connection !== "connected") && (
        <div role="status" className="absolute inset-0 flex flex-col items-center justify-center gap-2 bg-muted text-sm text-muted-foreground">
          <StageStatus {...stage} />
        </div>
      )}
    </div>
  )
}
