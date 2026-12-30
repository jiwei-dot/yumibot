import { useRef, useState } from "react"
import type { VisualPhase } from "@/components/ui/iridescent-frame"
import { IridescentViewport } from "@/components/ui/iridescent-viewport"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import { CommandCapsule } from "./CommandCapsule"
import { DesktopDock, type DockActions } from "./DesktopDock"
import { DesktopAnnotations } from "./DesktopAnnotations"
import { DesktopReply } from "./DesktopReply"
import { DesktopHud } from "./DesktopHud"
import { useLiveDrive } from "./useLiveDrive"
import { RegionSnip } from "./RegionSnip"
import { useTheaterPhase } from "./useTheaterPhase"
import { useSurfaceFocus } from "./useWorkspace"
import { VncCanvas, type StageProps } from "./VncCanvas"

interface Props extends DockActions {
  stage: StageProps
  setCopilotHost: (host: HTMLElement | null) => void
  chatPhase: VisualPhase
  snipping: boolean
  setSnipping: (value: boolean) => void
  deliver: (capture: Promise<File>) => Promise<void>
}

export function DesktopTheater({ stage, setCopilotHost, chatPhase = "ready", snipping, setSnipping, deliver, ...actions }: Props) {
  const focus = useSurfaceFocus()
  const { vnc } = stage
  const connected = vnc.connection === "connected" && !stage.busy
  const capsule = useRef<HTMLDivElement>(null)
  const canvas = connected ? vnc.getCanvas() : null
  const [chat, setChat] = useState(false)
  const live = useLiveDrive(connected, snipping)
  const visual = useTheaterPhase(live, chat ? chatPhase : "ready")

  async function reset() {
    await live.closeForReset()
    await actions.reset()
  }

  return (
    <Dialog open onOpenChange={open => { if (!open) actions.exit() }}>
      <DialogContent {...focus} showCloseButton={false} aria-describedby={undefined}
        onEscapeKeyDown={e => {
          if (snipping) setSnipping(false)
          else if (!live.escape()) {
            if (!chat) return
            setChat(false)
          }
          e.preventDefault()
          e.stopPropagation()
        }}
        className="block h-dvh w-screen max-w-none overflow-hidden rounded-none border-0 p-0 outline-none focus:outline-none sm:max-w-none data-[state=open]:animate-none">
        <DialogTitle className="sr-only">Cloud desktop</DialogTitle>
        <VncCanvas {...stage} snipping={snipping} onHumanInput={() => live.interrupt("human_input")} />
        {!snipping && connected && <>
          {live.hud && <DesktopHud hud={live.hud} canvas={canvas} />}
          {live.annotations.length > 0 && <DesktopAnnotations items={live.annotations} canvas={canvas}
            dismiss={() => live.dismiss("annotations")} />}
          {live.reply && <DesktopReply reply={live.reply} capsule={capsule} canvas={canvas}
            dismiss={() => live.dismiss("reply")} />}
          <IridescentViewport phase={visual.phase} />
        </>}
        <div hidden={snipping}>
          <DesktopDock {...actions} reset={reset} vnc={vnc} busy={!!stage.busy} snip={() => setSnipping(true)}
            voiceprint={{ state: live.voiceprint, enroll: live.enrollVoiceprint, toggle: live.toggleVoiceprint, clear: live.clearVoiceprint }} />
        </div>
        <div ref={capsule} hidden={snipping}
          className="pointer-events-none absolute inset-x-3 bottom-[calc(env(safe-area-inset-bottom,0px)+clamp(4.25rem,8dvh,5rem))] z-10 mx-auto max-w-md">
          {chat && <div data-slot="copilot-host" ref={setCopilotHost} className="mb-2 empty:hidden" />}
          <CommandCapsule {...visual} live={live} chat={chat} toggleChat={() => setChat(open => !open)} />
        </div>
        {snipping && <RegionSnip getCanvas={vnc.getCanvas} cancel={() => setSnipping(false)}
          deliver={async capture => {
            await deliver(capture)
            setChat(true)
          }} />}
      </DialogContent>
    </Dialog>
  )
}
