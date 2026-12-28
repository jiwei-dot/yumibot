import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import { DesktopDock, type DockActions } from "./DesktopDock"
import { RegionSnip } from "./RegionSnip"
import { useSurfaceFocus } from "./useWorkspace"
import { VncCanvas, type StageProps } from "./VncCanvas"

interface Props extends DockActions {
  stage: StageProps
  setCopilotHost: (host: HTMLElement | null) => void
  snipping: boolean
  setSnipping: (value: boolean) => void
  deliver: (capture: Promise<File>) => Promise<void>
}

export function DesktopTheater({ stage, setCopilotHost, snipping, setSnipping, deliver, ...actions }: Props) {
  const focus = useSurfaceFocus()
  const { vnc } = stage
  function snip() {
    vnc.control(false)
    setSnipping(true)
  }
  return (
    <Dialog open onOpenChange={open => { if (!open) actions.exit() }}>
      <DialogContent {...focus} showCloseButton={false} aria-describedby={undefined}
        onEscapeKeyDown={e => {
          if (snipping) {
            e.preventDefault()
            setSnipping(false)
          }
        }}
        className="block h-dvh w-screen max-w-none overflow-hidden rounded-none border-0 p-0 sm:max-w-none data-[state=open]:animate-none">
        <DialogTitle className="sr-only">Cloud desktop</DialogTitle>
        <VncCanvas {...stage} />
        {vnc.interactive && <div className="pointer-events-none absolute inset-0 ring-2 ring-inset ring-primary/70" />}
        <div hidden={snipping}>
          <DesktopDock {...actions} vnc={vnc} busy={!!stage.busy} snip={snip} />
          <div data-slot="copilot-host" data-connection={vnc.connection} ref={setCopilotHost}
            className="pointer-events-none absolute inset-x-3 bottom-[calc(env(safe-area-inset-bottom,0px)+clamp(3rem,6dvh,3.75rem))] z-10 mx-auto max-w-lg empty:hidden" />
        </div>
        {snipping && <RegionSnip getCanvas={vnc.getCanvas} cancel={() => setSnipping(false)} deliver={deliver} />}
      </DialogContent>
    </Dialog>
  )
}
