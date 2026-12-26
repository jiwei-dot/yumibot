import { useEffect, useRef, useState } from "react"
import RFB from "@novnc/novnc"
import { MousePointer2, RefreshCw } from "lucide-react"
import { socketURL } from "@/api/events"
import { Button } from "@/components/ui/button"

export default function VncCanvas() {
  const target = useRef<HTMLDivElement>(null)
  const client = useRef<RFB | null>(null)
  const [state, setState] = useState<"connecting" | "connected" | "disconnected">("connecting")
  const [control, setControl] = useState(false)
  const [attempt, setAttempt] = useState(0)

  useEffect(() => {
    const host = target.current!
    const screen = document.createElement("div")
    screen.className = "size-full"
    host.appendChild(screen)
    setState("connecting")
    setControl(false)
    let rfb: RFB
    try {
      rfb = new RFB(screen, socketURL("/api/sandbox/vnc"))
    } catch {
      screen.remove()
      setState("disconnected")
      return
    }
    client.current = rfb
    rfb.scaleViewport = true
    rfb.viewOnly = true
    function connected() { setState("connected") }
    function disconnected() {
      setState("disconnected")
      setControl(false)
    }
    function rejectChallenge() { rfb.disconnect() }
    rfb.addEventListener("connect", connected)
    rfb.addEventListener("disconnect", disconnected)
    rfb.addEventListener("credentialsrequired", rejectChallenge)
    return () => {
      client.current = null
      rfb.removeEventListener("connect", connected)
      rfb.removeEventListener("disconnect", disconnected)
      rfb.removeEventListener("credentialsrequired", rejectChallenge)
      rfb.disconnect()
      screen.remove()
    }
  }, [attempt])

  return (
    <div className="flex h-full flex-col gap-3">
      <div className="relative min-h-0 flex-1 overflow-hidden rounded-xl bg-muted">
        <div ref={target} className="size-full" />
        {state !== "connected" && (
          <div role="status" className="absolute inset-0 grid place-content-center bg-muted text-sm text-muted-foreground">
            {state === "connecting" ? "Connecting…" : "Desktop disconnected"}
          </div>
        )}
      </div>
      <div className="flex items-center justify-between gap-2">
        <Button variant="ghost" size="sm" onClick={() => setAttempt(n => n + 1)}><RefreshCw /> Reconnect</Button>
        <Button variant={control ? "secondary" : "default"} size="sm" disabled={state !== "connected"}
          aria-pressed={control} onClick={() => {
            if (!client.current) return
            client.current.viewOnly = control
            if (!control) client.current.focus()
            setControl(!control)
          }}><MousePointer2 /> {control ? "Release control" : "Take control"}</Button>
      </div>
    </div>
  )
}
