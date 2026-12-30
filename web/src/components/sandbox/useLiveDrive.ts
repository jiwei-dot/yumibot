import { useLayoutEffect, useRef, useState } from "react"
import type { LiveInterruptReason } from "@/api/liveTypes"
import { connect } from "./liveSession"
import { initial } from "./liveEvents"

export function useLiveDrive(connected: boolean, snipping: boolean) {
  const [view, setView] = useState(initial)
  const session = useRef<ReturnType<typeof connect> | undefined>(undefined)
  const retry = useRef<number>(undefined)

  useLayoutEffect(() => {
    if (!connected) {
      setView(initial)
      return
    }
    function reconnect() {
      session.current = undefined
      retry.current = window.setTimeout(start, 1500)
    }
    function start() {
      try {
        session.current = connect(setView, reconnect)
      } catch {
        setView({ ...initial, error: "Live unavailable" })
        reconnect()
      }
    }
    start()
    return () => {
      window.clearTimeout(retry.current)
      session.current?.close("disconnect")
      session.current = undefined
    }
  }, [connected])

  useLayoutEffect(() => {
    if (view.active) session.current?.suspend(snipping)
  }, [snipping, view.active])

  useLayoutEffect(() => {
    if (!view.micActivated || !view.muted || snipping) return
    const space = (e: KeyboardEvent) => e.code === "Space" || e.key === " "
    function down(e: KeyboardEvent) {
      if (!space(e) || e.altKey || e.ctrlKey || e.metaKey || e.isComposing ||
        (e.target instanceof Element && e.target.closest('button,input,textarea,[contenteditable],[role="menu"],canvas,[data-slot="vnc-canvas"]'))) return
      e.preventDefault()
      e.stopPropagation()
      if (!e.repeat) session.current?.push(true)
    }
    const release = () => session.current?.push(false)
    function up(e: KeyboardEvent) { if (space(e)) release() }
    window.addEventListener("keydown", down, true)
    window.addEventListener("keyup", up, true)
    window.addEventListener("blur", release)
    return () => {
      window.removeEventListener("keydown", down, true)
      window.removeEventListener("keyup", up, true)
      window.removeEventListener("blur", release)
    }
  }, [view.micActivated, view.muted, snipping])

  return {
    ...view,
    dismiss: (layer: "annotations" | "reply") => session.current?.dismiss(layer),
    interrupt: (reason: LiveInterruptReason) => session.current?.interrupt(reason),
    toggleMute: () => session.current?.toggleMute(),
    enrollVoiceprint: () => session.current?.enrollVoiceprint(),
    toggleVoiceprint: () => session.current?.toggleVoiceprint(),
    clearVoiceprint: () => session.current?.clearVoiceprint(),
    toggleVoiceOut: () => session.current?.toggleVoiceOut(),
    sendUtterance: (text: string) => session.current?.sendUtterance(text),
    confirm: (approved: boolean) => session.current?.confirm(approved),
    closeForReset() {
      window.clearTimeout(retry.current)
      const released = session.current?.close("reset")
      session.current = undefined
      setView(initial)
      return released
    },
    escape() {
      if (!session.current?.busy() && !view.ask && !view.annotations.length && !view.reply) return false
      session.current?.interrupt("esc")
      return true
    },
  }
}

export type LiveDrive = ReturnType<typeof useLiveDrive>
