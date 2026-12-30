import { useCallback, useMemo, useRef, useState } from "react"
import type { DesktopMode, WorkspaceBridgeValue } from "@/components/layout/WorkspaceBridge"
import type { VisualPhase } from "@/components/ui/iridescent-frame"

type Receiver = (file: File) => void

export function useWorkspace() {
  const [filesOpen, setFilesOpen] = useState(false)
  const [desktopMode, setDesktopMode] = useState<DesktopMode>("closed")
  const [copilotHost, setCopilotHost] = useState<HTMLElement | null>(null)
  const [interactive, control] = useState(true)
  const [chatPhase, reportChatPhase] = useState<VisualPhase>("ready")
  const receivers = useRef(new Set<Receiver>())

  const openDesktop = useCallback<WorkspaceBridgeValue["openDesktop"]>(options => {
    setDesktopMode("theater")
    control(options?.interactive ?? true)
  }, [])
  const takeOver = useCallback(() => openDesktop({ interactive: true }), [openDesktop])
  const releaseControl = useCallback(() => control(false), [])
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
    if (mode === "closed") control(true)
    setDesktopMode(mode)
  }

  const bridge = useMemo(() => ({
    desktopMode, copilotHost, reportChatPhase, openDesktop, openFiles, takeOver, releaseControl, registerSnip,
  }), [desktopMode, copilotHost, reportChatPhase, openDesktop, openFiles, takeOver, releaseControl, registerSnip])

  return {
    bridge,
    drawer: { open: filesOpen, onOpenChange: setFilesOpen },
    workspace: { mode: desktopMode, changeMode, setCopilotHost, interactive, control, chatPhase, deliver },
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
