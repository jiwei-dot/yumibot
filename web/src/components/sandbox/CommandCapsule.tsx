import { useRef, useState } from "react"
import { Check, MessageSquare, Mic, MicOff, Square, Volume2, VolumeX } from "lucide-react"
import { Button } from "@/components/ui/button"
import { IridescentFrame } from "@/components/ui/iridescent-frame"
import { cn } from "@/lib/utils"
import { working } from "./liveSession"
import type { LiveDrive } from "./useLiveDrive"
import type { useTheaterPhase } from "./useTheaterPhase"

type Props = ReturnType<typeof useTheaterPhase> & {
  live: LiveDrive
  chat: boolean
  toggleChat: () => void
}

function Waveform({ level, speaking }: { level: number; speaking: boolean }) {
  return (
    <span aria-hidden="true" data-slot="waveform" className="flex h-6 items-center gap-0.5 text-brand">
      {[7, 14, 21, 12, 18, 9, 5].map((height, index) => (
        <span key={index} className={cn("w-0.5 rounded-full bg-current motion-safe:transition-[height] motion-safe:duration-100",
          speaking && "motion-safe:animate-pulse")}
          style={{ height: 3 + height * (speaking ? 0.78 : level), animationDelay: index * -120 + "ms" }} />
      ))}
    </span>
  )
}

export function CommandCapsule({ live, phase, interact, done, chat, toggleChat }: Props) {
  const [draft, setDraft] = useState("")
  const bar = useRef<HTMLDivElement>(null)
  const listening = !live.muted || live.pushing
  const speaking = live.speaking || live.state === "speaking"
  const acting = working(live.state)
  const { ask, notice } = live
  const output = live.voiceOut ? "Disable voice output" : "Enable voice output"
  const step = notice?.text || notice?.goal || live.hud?.label || live.goal || "正在执行…"
  const caption = live.error || live.transcript || (speaking && live.spoken) ||
    (done && (notice?.text || "已完成")) || (!notice?.done && notice?.text)

  return (
    <IridescentFrame phase={phase} className="pointer-events-auto w-full" innerClassName="p-1.5">
      <div ref={bar} data-slot="command-capsule" tabIndex={-1}
        className={cn("flex items-center gap-1 pl-2 outline-none", ask && "flex-wrap justify-end")}>
        {ask ? (
          <div role="group" aria-label="Confirm action" className="flex min-w-0 basis-full flex-wrap items-center gap-2 border-b p-2">
            <p role="status" className="max-h-[25dvh] min-w-32 flex-1 overflow-y-auto text-sm wrap-anywhere">{ask.text}</p>
            <Button size="sm" variant="ghost" onClick={() => live.confirm(false)}>取消</Button>
            <Button size="sm" onClick={() => live.confirm(true)}>确认</Button>
          </div>
        ) : acting ? (
          <div role="status" className="flex min-w-0 flex-1 items-center gap-2 text-sm">
            <span title={step} className="shimmer truncate">{step}</span>
            {!!notice?.step && <span className="shrink-0 text-xs text-muted-foreground tabular-nums">
              · {notice.step}{notice.max_steps && "/" + notice.max_steps}
            </span>}
          </div>
        ) : (
          <div className="flex min-w-0 flex-1 items-center gap-2">
            {done ? <Check className="size-4 shrink-0 text-brand" /> :
              (listening || speaking) && <Waveform level={live.level} speaking={speaking} />}
            <div className="relative min-w-0 flex-1">
              <input aria-label="Live command" placeholder="说或输入指令，直接执行…" value={draft}
                disabled={!live.active} enterKeyHint="send" autoComplete="off"
                className={cn("h-9 w-full bg-transparent text-sm outline-none placeholder:text-muted-foreground",
                  caption && "placeholder:text-transparent")}
                onFocus={() => interact("focused")} onBlur={() => interact()}
                onChange={event => { setDraft(event.target.value); interact("typing") }}
                onKeyDown={event => {
                  if (event.key !== "Enter" || event.nativeEvent.isComposing || !draft.trim()) return
                  event.preventDefault()
                  live.sendUtterance(draft)
                  setDraft("")
                  event.currentTarget.blur()
                }} />
              {!draft && caption && <span role="status" className={cn(
                "pointer-events-none absolute inset-x-0 top-1/2 -translate-y-1/2 truncate text-sm",
                live.error && "text-destructive", done && "text-muted-foreground",
              )}>{caption}</span>}
            </div>
          </div>
        )}
        {(acting || speaking) && <Button size="icon-sm" variant="secondary" className="rounded-full"
          aria-label="Stop action" title="Stop action" onClick={() => live.interrupt("stop")}>
          <Square className="size-3 fill-current" />
        </Button>}
        <Button size="icon-sm" variant={listening ? "default" : "ghost"} className="rounded-full"
          aria-label="Live Voice" aria-pressed={listening} disabled={!live.active}
          title={listening ? "Mute microphone" : live.micActivated ? "Live Voice · Hold Space to talk" : "Live Voice"} onClick={event => {
            if (listening && event.detail) bar.current?.focus()
            live.toggleMute()
          }}>
          {listening ? <Mic /> : <MicOff />}
        </Button>
        <Button size="icon-sm" variant="ghost" className="rounded-full text-muted-foreground" disabled={!live.active}
          aria-label={output} title={output} aria-pressed={live.voiceOut} onClick={live.toggleVoiceOut}>
          {live.voiceOut ? <Volume2 /> : <VolumeX />}
        </Button>
        <span className="h-4 w-px bg-border" />
        <Button size="icon-sm" variant={chat ? "secondary" : "ghost"} className="rounded-full text-muted-foreground"
          aria-label="Chat" title="Chat" aria-expanded={chat} onClick={toggleChat}><MessageSquare /></Button>
      </div>
    </IridescentFrame>
  )
}
