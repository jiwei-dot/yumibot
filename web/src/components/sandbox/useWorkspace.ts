import { useCallback, useMemo, useRef, useState } from "react"
import type { DesktopMode, WorkspaceBridgeValue } from "@/components/layout/WorkspaceBridge"

type Receiver = (file: File) => void

export function useWorkspace() {
  const [filesOpen, setFilesOpen] = useState(false)
  const [desktopMode, setDesktopMode] = useState<DesktopMode>("closed")
  const [copilotHost, setCopilotHost] = useState<HTMLElement | null>(null)
  const [request, setRequest] = useState<boolean>()
  const receivers = useRef(new Set<Receiver>())

  const openDesktop = useCallback<WorkspaceBridgeValue["openDesktop"]>(options => {
    setDesktopMode("theater")
    setRequest(!!options?.interactive)
  }, [])
  const takeOver = useCallback(() => openDesktop({ interactive: true }), [openDesktop])
  const releaseControl = useCallback(() => setRequest(false), [])
  const openFiles = useCallback(() => setFilesOpen(true), [])
  const registerSnip = useCallback((receive: Receiver) => {
    receivers.current.add(receive)
    return () => { receivers.current.delete(receive) }
  }, [])

  async function deliver(capture: Promise<File>) {
    // Encoding may finish after a thread switch. Never send to a different chat.
    const receive = Array.from(receivers.current).at(-1)
    const file = await capture
    if (!receive || !receivers.current.has(receive)) throw new Error("No active chat to receive this screenshot.")
    receive(file)
  }

  function changeMode(mode: DesktopMode) {
    setRequest(undefined)
    setDesktopMode(mode)
  }

  const bridge = useMemo(() => ({
    desktopMode, copilotHost, openDesktop, openFiles, takeOver, releaseControl, registerSnip,
  }), [desktopMode, copilotHost, openDesktop, openFiles, takeOver, releaseControl, registerSnip])

  return {
    bridge,
    drawer: { open: filesOpen, onOpenChange: setFilesOpen },
    workspace: { mode: desktopMode, changeMode, setCopilotHost, request, setRequest, deliver },
  }
}

// Bridge actions can open surfaces from the header or chat without a Radix Trigger.
export function useSurfaceFocus() {
  const trigger = useRef<Element | null>(null)
  return {
    onOpenAutoFocus() { trigger.current = document.activeElement },
    onCloseAutoFocus(event: Event) {
      event.preventDefault()
      if (trigger.current instanceof HTMLElement && trigger.current.isConnected) trigger.current.focus()
    },
  }
}
