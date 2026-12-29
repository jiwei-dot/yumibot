import { Moon, Power, RefreshCw } from "lucide-react"
import { useLayoutEffect, useRef, type PointerEvent } from "react"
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
  const travel = useRef<{ x: number, y: number, distance: number } | null>(null)
  useLayoutEffect(() => { travel.current = null }, [vnc.interactive])

  function move({ clientX: x, clientY: y }: PointerEvent) {
    const last = travel.current
    if (!last) {
      travel.current = { x, y, distance: 0 }
      return
    }
    const dx = x - last.x, dy = y - last.y
    if (Math.abs(dx) <= 1 && Math.abs(dy) <= 1) return
    last.x = x
    last.y = y
    last.distance += Math.hypot(dx, dy)
    if (last.distance >= 28) {
      last.distance = 0
      takeover?.()
    }
  }
  return (
    <div data-slot="desktop-stage" className="absolute inset-0 overflow-hidden bg-muted">
      <div ref={vnc.setHost} data-slot="vnc-canvas"
        onPointerMoveCapture={takeover && move} onPointerLeave={() => { travel.current = null }}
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
