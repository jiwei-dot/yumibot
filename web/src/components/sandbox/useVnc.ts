import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react"
import type RFB from "@novnc/novnc"
import { socketURL } from "@/api/events"

type Connection = "connecting" | "connected" | "disconnected"
const backoff = [1000, 2000, 4000]

function release(rfb: RFB) {
  rfb.resizeSession = false
  rfb.viewOnly = true
}

export function useVnc(active: boolean) {
  const client = useRef<RFB | null>(null)
  const retries = useRef(0)
  const [parking] = useState(() => document.createElement("div"))
  const [screen] = useState(() => {
    const element = document.createElement("div")
    element.className = "size-full"
    return element
  })
  const [connection, setConnection] = useState<Connection>("connecting")
  const [interactive, setInteractive] = useState(false)
  const [attempt, setAttempt] = useState(0)

  const setHost = useCallback((host: HTMLDivElement | null) => {
    if (!host) return
    host.appendChild(screen)
    return () => {
      // A closing portal can outlive the next host.
      if (screen.parentElement === host) parking.appendChild(screen)
    }
  }, [screen, parking])

  const reconnect = useCallback(() => {
    retries.current = 0
    setAttempt(n => n + 1)
  }, [])

  useEffect(() => {
    setInteractive(false)
    setConnection("connecting")
    if (!active) {
      retries.current = 0
      return
    }
    let disposed = false
    let timer: number | undefined
    let instance: RFB | undefined
    function connected() {
      retries.current = 0
      setConnection("connected")
    }
    function disconnected() {
      if (disposed || timer !== undefined) return
      if (client.current) release(client.current)
      client.current = null
      setInteractive(false)
      setConnection("disconnected")
      const delay = backoff[retries.current++]
      if (delay) timer = window.setTimeout(() => setAttempt(n => n + 1), delay)
    }
    function rejectChallenge() { client.current?.disconnect() }
    function visible() {
      if (document.visibilityState !== "visible") return
      if (!client.current) reconnect()
      else client.current.scaleViewport = true
    }
    document.addEventListener("visibilitychange", visible)
    import("@novnc/novnc").then(({ default: RFB }) => {
      if (disposed) return
      const rfb = new RFB(screen, socketURL("/api/sandbox/vnc"))
      instance = rfb
      client.current = rfb
      rfb.scaleViewport = true
      rfb.background = "transparent"
      release(rfb)
      rfb.addEventListener("connect", connected)
      rfb.addEventListener("disconnect", disconnected)
      rfb.addEventListener("credentialsrequired", rejectChallenge)
    }).catch(() => { if (!disposed) disconnected() })

    return () => {
      disposed = true
      document.removeEventListener("visibilitychange", visible)
      window.clearTimeout(timer)
      const rfb = instance
      if (!rfb) return
      rfb.removeEventListener("connect", connected)
      rfb.removeEventListener("disconnect", disconnected)
      rfb.removeEventListener("credentialsrequired", rejectChallenge)
      if (client.current === rfb) {
        client.current = null
        release(rfb)
        rfb.disconnect()
      }
    }
  }, [active, attempt, screen, reconnect])

  const control = useCallback((enabled: boolean) => {
    const rfb = client.current
    if (!rfb || connection !== "connected") return
    if (enabled) rfb.viewOnly = false
    else release(rfb)
    setInteractive(enabled)
  }, [connection])

  useLayoutEffect(() => { if (interactive) client.current?.focus() }, [interactive])

  const setResizeEnabled = useCallback((enabled: boolean) => {
    const rfb = client.current
    if (rfb && rfb.resizeSession !== enabled) rfb.resizeSession = enabled && !rfb.viewOnly
  }, [])

  // Reset must wait for the server to release the VNC activity hold.
  function whenDisconnected() {
    const rfb = client.current
    if (!rfb) return Promise.resolve()
    return new Promise<void>(resolve => {
      rfb.addEventListener("disconnect", () => resolve())
    })
  }

  return {
    setHost, getCanvas: () => screen.querySelector("canvas"), connection, interactive,
    control, setResizeEnabled, reconnect, whenDisconnected,
  }
}

export type Vnc = ReturnType<typeof useVnc>
