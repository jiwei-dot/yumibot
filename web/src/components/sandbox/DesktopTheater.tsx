import { useCallback, useLayoutEffect, useRef, useState } from "react"
import { AudioLines, Mic, MicOff, Square, Volume2, VolumeX } from "lucide-react"
import { Button } from "@/components/ui/button"
import type { VisualPhase } from "@/components/ui/iridescent-frame"
import { IridescentViewport } from "@/components/ui/iridescent-viewport"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import { DesktopDock, type DockActions } from "./DesktopDock"
import { DesktopHud } from "./DesktopHud"
import { useLiveDrive } from "./useLiveDrive"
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

function LiveBar({ live }: { live: ReturnType<typeof useLiveDrive> }) {
  const bar = useRef<HTMLDivElement>(null)
  const muted = live.muted && !live.pushing
  const status = live.asrAvailable === undefined ? "Connecting…" : muted ? "Hold Space to talk" :
    live.state === "idle" || live.pushing ? "Listening" : live.state
  const caption = live.error || live.transcript || live.spoken || live.finalTranscript
  const mute = muted ? "Unmute microphone" : "Mute microphone"
  const output = live.voiceOut ? "Disable voice output" : "Enable voice output"
  return (
    <div ref={bar} tabIndex={-1} data-slot="live-bar"
      className="pointer-events-auto mx-auto mb-2 flex w-fit max-w-full items-center gap-1 rounded-2xl border border-border/90 bg-card/95 p-1 pl-3 text-card-foreground shadow-lg backdrop-blur">
      {live.active && <div aria-hidden="true" className="flex h-5 items-center gap-0.5 text-primary">
        {[9, 16, 22, 14, 8].map(height => <span key={height}
          className="w-0.5 rounded-full bg-current motion-safe:transition-[height]" style={{ height: 3 + live.level * height }} />)}
      </div>}
      <div className="min-w-0 px-1.5 text-xs">
        {live.active && <div className="truncate font-medium text-primary capitalize">{status}</div>}
        {caption && <div role="status" title={caption} className="truncate">{caption}</div>}
      </div>
      {live.active && <>
        <Button variant="ghost" size="icon-sm" aria-label={mute} title={mute} onClick={event => {
          // Keep Space available for push-to-talk after a pointer click.
          if (!live.muted && event.detail) bar.current?.focus()
          live.toggleMute()
        }}>
          {muted ? <MicOff /> : <Mic />}
        </Button>
        <Button variant="ghost" size="icon-sm" aria-label={output} title={output} onClick={live.toggleVoiceOut}>
          {live.voiceOut ? <Volume2 /> : <VolumeX />}
        </Button>
      </>}
      <Button variant="ghost" size="icon-sm" aria-label="Stop Live" title="Stop Live" onClick={live.stop}>
        <Square className="size-3.5 fill-current text-destructive" />
      </Button>
    </div>
  )
}

export function DesktopTheater({ stage, setCopilotHost, snipping, setSnipping, deliver, ...actions }: Props) {
  const focus = useSurfaceFocus()
  const { vnc } = stage
  const [phase, setPhase] = useState<VisualPhase>("ready")

  const live = useLiveDrive()
  const working = live.state === "thinking" || live.state === "acting"
  const previous = useRef(vnc.interactive)
  useLayoutEffect(() => {
    if (vnc.interactive && !previous.current) live.interrupt("take_control")
    previous.current = vnc.interactive
  }, [vnc.interactive, live.interrupt])

  // The Pill is portaled from ChatThread. Observe only its mount and phase, never streamed content.
  const bindHost = useCallback((host: HTMLDivElement | null) => {
    setCopilotHost(host)
    if (!host) return
    const sync = () => setPhase((host.firstElementChild?.getAttribute("data-phase") as VisualPhase) ?? "ready")
    const changes = new MutationObserver(sync)
    const bind = () => {
      changes.disconnect()
      if (host.firstElementChild) changes.observe(host.firstElementChild, { attributeFilter: ["data-phase"] })
      sync()
    }
    const mounts = new MutationObserver(bind)
    mounts.observe(host, { childList: true })
    bind()
    return () => {
      mounts.disconnect()
      changes.disconnect()
      setCopilotHost(null)
    }
  }, [setCopilotHost])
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
          } else if (live.escape()) {
            e.preventDefault()
            e.stopPropagation()
          }
        }}
        className="block h-dvh w-screen max-w-none overflow-hidden rounded-none border-0 p-0 outline-none focus:outline-none sm:max-w-none data-[state=open]:animate-none">
        <DialogTitle className="sr-only">Cloud desktop</DialogTitle>
        <VncCanvas {...stage} />
        {!snipping && vnc.connection === "connected" && <>
          {live.hud && <DesktopHud hud={live.hud} canvas={vnc.getCanvas()} />}
          <IridescentViewport phase={working ? "working" : phase} />
        </>}
        <div hidden={snipping}>
          <div className="absolute top-3 left-1/2 flex -translate-x-1/2 items-center gap-1.5 [&>header]:static [&>header]:translate-x-0">
            <Button variant={live.active ? "default" : "outline"} size="sm" aria-label="Live Voice" title="Live Voice"
              className="h-10 rounded-2xl shadow-lg sm:h-10" aria-pressed={live.active}
              disabled={!live.active && vnc.connection !== "connected"} onClick={live.active ? live.stop : live.start}>
              <AudioLines /><span className="hidden sm:inline">Live</span>
            </Button>
            <DesktopDock {...actions} vnc={vnc} busy={!!stage.busy} snip={snip} />
          </div>
        </div>
        <div hidden={snipping}
          className="pointer-events-none absolute inset-x-3 bottom-[calc(env(safe-area-inset-bottom,0px)+clamp(3rem,6dvh,3.75rem))] z-10 mx-auto max-w-lg">
          {(live.active || live.error) && <LiveBar live={live} />}
          <div data-slot="copilot-host" data-connection={vnc.connection} ref={bindHost} className="empty:hidden" />
        </div>
        {snipping && <RegionSnip getCanvas={vnc.getCanvas} cancel={() => setSnipping(false)} deliver={deliver} />}
      </DialogContent>
    </Dialog>
  )
}
