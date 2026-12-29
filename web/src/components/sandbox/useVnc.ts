import { useCallback, useEffect, useEffectEvent, useLayoutEffect, useRef, useState } from "react"
import type RFB from "@novnc/novnc"
import { socketURL } from "@/api/events"

type Connection = "connecting" | "connected" | "disconnected"
const backoff = [1000, 2000, 4000, 8000, 10000]

function release(rfb: RFB) {
  rfb.resizeSession = false
  rfb.viewOnly = true
}

function snapshot(canvas: HTMLCanvasElement | null) {
  if (!canvas || !canvas.width || !canvas.height) return null
  try {
    const frame = canvas.toDataURL("image/jpeg", 0.8)
    return frame?.startsWith("data:image/") ? frame : null
  } catch {
    return null
  }
}

export function useVnc(active: boolean, enabled: boolean, control: (enabled: boolean) => void) {
  const client = useRef<RFB | null>(null)
  const retries = useRef(0)
  const [parking] = useState(() => document.createElement("div"))
  const [screen] = useState(() => {
    const element = document.createElement("div")
    element.className = "size-full"
    return element
  })
  const [connection, setConnection] = useState<Connection>("connecting")
  const [frozenFrame, setFrozenFrame] = useState<string | null>(null)
  const interactive = active && enabled && connection === "connected"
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

  const freeze = useEffectEvent((canvas: HTMLCanvasElement | null, backup: string | null) => {
    if (!active || !screen.isConnected) return
    // noVNC detaches its screen before dispatching disconnect.
    setFrozenFrame(snapshot(screen.querySelector("canvas") ?? canvas) ?? backup)
  })

  useEffect(() => {
    setConnection("connecting")
    if (!active) {
      setFrozenFrame(null)
      retries.current = 0
      return
    }
    let disposed = false
    let timer: number | undefined
    let instance: RFB | undefined
    let frameTimer: number | undefined
    let canvas: HTMLCanvasElement | null = null
    let lastFrame: string | null = null
    function connected() {
      retries.current = 0
      setFrozenFrame(null)
      setConnection("connected")
      canvas = screen.querySelector("canvas")
      frameTimer = window.setInterval(() => {
        if (document.visibilityState === "visible") lastFrame = snapshot(canvas) ?? lastFrame
      }, 2000)
    }
    function stopCapture() {
      if (frameTimer === undefined) return
      window.clearInterval(frameTimer)
      frameTimer = undefined
      freeze(canvas, lastFrame)
      canvas = null
      lastFrame = null
    }
    function disconnected() {
      if (disposed || timer !== undefined) return
      stopCapture()
      if (client.current) release(client.current)
      client.current = null
      setConnection("disconnected")
      const delay = backoff[Math.min(retries.current++, backoff.length - 1)]
      timer = window.setTimeout(() => setAttempt(n => n + 1), delay)
    }
    function rejectChallenge() { client.current?.disconnect() }
    function visible() {
      if (document.visibilityState !== "visible") return
      if (!client.current) reconnect()
      else client.current.scaleViewport = true
    }
    document.addEventListener("visibilitychange", visible)
    window.addEventListener("online", reconnect)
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
      window.removeEventListener("online", reconnect)
      window.clearTimeout(timer)
      stopCapture()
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

  useLayoutEffect(() => {
    const rfb = client.current
    if (!rfb) return
    if (!interactive) return release(rfb)
    rfb.viewOnly = false
    rfb.resizeSession = true
    rfb.focus()
  }, [interactive])

  // Reset must wait for the server to release the VNC activity hold.
  function whenDisconnected() {
    const rfb = client.current
    if (!rfb) return Promise.resolve()
    return new Promise<void>(resolve => {
      rfb.addEventListener("disconnect", () => resolve())
    })
  }

  return {
    setHost, getCanvas: () => screen.querySelector("canvas"), connection, interactive, frozenFrame,
    control, reconnect, whenDisconnected,
  }
}

export type Vnc = ReturnType<typeof useVnc>
