import { LockOpen, Moon, Power, RefreshCw } from "lucide-react"
import { useWorkspaceBridge } from "@/components/layout/WorkspaceBridge"
import { Button } from "@/components/ui/button"
import type { Vnc } from "./useVnc"

export interface StageProps {
  onHumanInput?: () => void
  snipping?: boolean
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

const statusPill = "absolute top-16 left-1/2 flex -translate-x-1/2 items-center gap-2 rounded-full border bg-card/90 px-3 py-1.5 text-xs whitespace-nowrap text-card-foreground shadow-md backdrop-blur-sm"

export function VncCanvas(stage: StageProps) {
  const { vnc, running, busy } = stage
  const { desktopMode, openDesktop } = useWorkspaceBridge()
  const takeover = vnc.interactive ? stage.onHumanInput : undefined
  const showStatus = busy || !running || vnc.connection !== "connected"
  const frozen = running && !busy && vnc.connection !== "connected" && vnc.frozenFrame

  function unlock() {
    // PiP remains view-only until the desktop is expanded.
    if (desktopMode === "pip") openDesktop()
    else vnc.control(true)
  }

  return (
    <div data-slot="desktop-stage" className="absolute inset-0 overflow-hidden bg-muted">
      <div ref={vnc.setHost} data-slot="vnc-canvas"
        onPointerDownCapture={takeover} onMouseDownCapture={takeover} onWheelCapture={takeover} onKeyDownCapture={takeover}
        className="absolute inset-0 [&_canvas]:outline-none [&_div]:outline-none" inert={!vnc.interactive} />
      {!showStatus && !stage.snipping && !vnc.interactive && (
        <div role="status" className={statusPill}>
          只读模式
          <Button size="xs" className="rounded-full" onClick={unlock}>
            <LockOpen /> 解锁操作
          </Button>
        </div>
      )}
      {frozen ? (
        <>
          <img src={frozen} alt="" aria-hidden="true" className="pointer-events-none absolute inset-0 size-full object-contain" />
          <div role="status" className={statusPill}>
            {vnc.connection === "disconnected" ? (
              <>
                网络已断开
                <Button variant="outline" size="xs" className="rounded-full" onClick={vnc.reconnect}>
                  <RefreshCw /> Reconnect
                </Button>
              </>
            ) : "正在重连…"}
          </div>
        </>
      ) : showStatus && (
        <div role="status" className="absolute inset-0 flex flex-col items-center justify-center gap-2 bg-muted text-sm text-muted-foreground">
          <StageStatus {...stage} />
        </div>
      )}
    </div>
  )
}
