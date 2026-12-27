import { useCallback, useEffect, useRef, useState } from "react"
import type RFB from "@novnc/novnc"
import { socketURL } from "@/api/events"

type Connection = "connecting" | "connected" | "disconnected"

export function useVnc(active: boolean) {
  const previewHost = useRef<HTMLDivElement>(null)
  const client = useRef<RFB | null>(null)
  const [screen] = useState(() => {
    const element = document.createElement("div")
    element.className = "size-full"
    return element
  })
  const [connection, setConnection] = useState<Connection>("connecting")
  const [interactive, setInteractive] = useState(false)
  const [attempt, setAttempt] = useState(0)

  // The portal mounts after the panel. Move the same RFB target back on portal teardown.
  const dialogHost = useCallback((host: HTMLDivElement | null) => {
    if (!host) return
    host.appendChild(screen)
    return () => { previewHost.current?.appendChild(screen) }
  }, [screen])

  useEffect(() => {
    previewHost.current?.appendChild(screen)
    return () => screen.remove()
  }, [screen])

  useEffect(() => {
    setInteractive(false)
    setConnection("connecting")
    if (!active) return
    let disposed = false
    function connected() { setConnection("connected") }
    function disconnected() {
      if (client.current) client.current.viewOnly = true
      setInteractive(false)
      setConnection("disconnected")
    }
    function rejectChallenge() { client.current?.disconnect() }

    import("@novnc/novnc").then(({ default: RFB }) => {
      if (disposed) return
      const rfb = new RFB(screen, socketURL("/api/sandbox/vnc"))
      client.current = rfb
      rfb.scaleViewport = true
      rfb.resizeSession = false
      rfb.background = "transparent"
      rfb.viewOnly = true
      rfb.addEventListener("connect", connected)
      rfb.addEventListener("disconnect", disconnected)
      rfb.addEventListener("credentialsrequired", rejectChallenge)
    }).catch(() => { if (!disposed) disconnected() })

    return () => {
      disposed = true
      const rfb = client.current
      if (!rfb) return
      client.current = null
      rfb.removeEventListener("connect", connected)
      rfb.removeEventListener("disconnect", disconnected)
      rfb.removeEventListener("credentialsrequired", rejectChallenge)
      rfb.viewOnly = true
      rfb.disconnect()
    }
  }, [active, attempt, screen])

  function control(enabled: boolean) {
    const rfb = client.current
    if (!rfb || connection !== "connected") return
    rfb.viewOnly = !enabled
    setInteractive(enabled)
    if (enabled) rfb.focus()
  }

  return { previewHost, dialogHost, connection, interactive, control, reconnect: () => setAttempt(n => n + 1) }
}

export type Vnc = ReturnType<typeof useVnc>
