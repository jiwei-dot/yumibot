import { useLayoutEffect, useState } from "react"
import type { Sandbox } from "@/api/types"
import type { DesktopMode } from "@/components/layout/WorkspaceBridge"
import { DesktopPip } from "./DesktopPip"
import { DesktopTheater } from "./DesktopTheater"
import { useSandboxSession } from "./useSandboxSession"
import { useVnc } from "./useVnc"
import type { useWorkspace } from "./useWorkspace"

type Props = ReturnType<typeof useWorkspace>["workspace"] & {
  initial: Sandbox
  onRunningChange: (running: boolean) => void
}

export function DesktopWorkspace({ initial, mode, changeMode, request, setRequest, setCopilotHost, deliver, onRunningChange }: Props) {
  const session = useSandboxSession(initial, mode !== "closed")
  const { running, busy, wake } = session
  const vnc = useVnc(mode !== "closed" && running && !busy)
  const [snipping, setSnipping] = useState(false)
  const { control, connection, interactive, setResizeEnabled } = vnc

  useLayoutEffect(() => onRunningChange(running), [running, onRunningChange])
  useLayoutEffect(() => {
    if (connection !== "connected") setSnipping(false)
    if (request === undefined) return
    if (request && mode === "theater" && connection === "connecting") return
    control(request && mode === "theater" && !snipping)
    setRequest(undefined)
  }, [request, setRequest, mode, control, connection, snipping])

  useLayoutEffect(() => {
    setResizeEnabled(mode === "theater" && interactive && !snipping)
  }, [mode, interactive, snipping, setResizeEnabled])

  function switchTo(next: DesktopMode) {
    control(false)
    setSnipping(false)
    changeMode(next)
  }

  const stage = { vnc, running, busy, wake }
  const exit = () => switchTo("closed")
  if (mode === "closed") return null
  if (mode === "pip") return <DesktopPip stage={stage} expand={() => switchTo("theater")} exit={exit} />
  return (
    <DesktopTheater stage={stage} state={session.state} setCopilotHost={setCopilotHost}
      snipping={snipping} setSnipping={setSnipping} deliver={deliver}
      reset={() => session.reset(vnc.whenDisconnected())} minimize={() => switchTo("pip")} exit={exit} />
  )
}
