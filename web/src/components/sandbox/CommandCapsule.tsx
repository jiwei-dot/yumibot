import { useRef, useState } from "react"
import { Check, MessageSquare, Mic, MicOff, ShieldCheck, Square, Volume2, VolumeX } from "lucide-react"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { IridescentFrame } from "@/components/ui/iridescent-frame"
import { cn } from "@/lib/utils"
import { working } from "./liveEvents"
import type { LiveDrive } from "./useLiveDrive"
import type { useTheaterPhase } from "./useTheaterPhase"

type Props = ReturnType<typeof useTheaterPhase> & {
  live: LiveDrive
  chat: boolean
  toggleChat: () => void
}

function Waveform({ level, speaking }: { level: number; speaking: boolean }) {
  return (
    <span aria-hidden="true" data-slot="waveform" className="flex h-5 items-center gap-0.5 text-foreground/80">
      {[8, 16, 12, 6].map((height, index) => (
        <span key={index} className={cn("w-0.5 rounded-full bg-current motion-safe:transition-[height] motion-safe:duration-100",
          speaking && "motion-safe:animate-pulse")}
          style={{ height: 3 + height * (speaking ? 0.78 : level), animationDelay: index * -120 + "ms" }} />
      ))}
    </span>
  )
}

function VoiceprintLock({ live }: { live: LiveDrive }) {
  const { enrolled, enabled, enrolling } = live.voiceprint
  const locked = enrolled && enabled
  const title = enrolling ? "正在录入声纹" : !enrolled ? "只听我说话（首次 3 秒锁定声纹）" :
    locked ? "声纹锁已开启 · 只听我说话（点击暂停）" : "声纹锁已暂停（点击开启）"
  const button = (
    <Button size="icon-sm" variant={locked ? "secondary" : "ghost"} disabled={enrolling}
      className={cn("rounded-full", locked ? "text-brand" : "text-muted-foreground")}
      aria-label="Voiceprint lock" title={title} aria-pressed={locked} onClick={enrolled ? undefined : live.toggleVoiceprint}>
      <ShieldCheck />
    </Button>
  )
  if (!enrolled || enrolling) return button
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>{button}</DropdownMenuTrigger>
      <DropdownMenuContent side="top" align="center">
        <DropdownMenuItem onSelect={live.toggleVoiceprint}>{enabled ? "暂停声纹锁" : "开启声纹锁"}</DropdownMenuItem>
        <DropdownMenuItem onSelect={live.enrollVoiceprint}>重新校准 3 秒</DropdownMenuItem>
        <DropdownMenuItem variant="destructive" onSelect={live.clearVoiceprint}>清除声纹</DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

export function CommandCapsule({ live, phase, interact, done, chat, toggleChat }: Props) {
  const [draft, setDraft] = useState("")
  const bar = useRef<HTMLDivElement>(null)
  const listening = !live.muted || live.pushing
  const speaking = live.speaking || live.state === "speaking"
  const acting = working(live.state)
  const { ask, notice, listenState, voiceprint } = live
  const enrolling = voiceprint.available && voiceprint.enrolling
  const clarify = ask?.ask_kind === "clarify"
  const status = {
    off: "Talk or type", listening: live.pushing ? "按住说话" : live.browserASR ? "浏览器听写中" : "Talk or type",
    speech: "正在聆听…", decoding: "正在识别…", unavailable: "语音识别不可用",
  }[listenState]
  const placeholder = !live.active ? "正在重连云电脑…" : speaking ? "正在播报…" : status
  const output = live.voiceOut ? "Disable voice output" : "Enable voice output"
  const label = notice?.text?.replace(/^\s*\[?\d+\s*\/\s*\d+\]?\s+/, "")
  const step = label || live.hud?.label || notice?.goal || live.goal || "正在执行…"
  const caption = live.error || live.transcript || (speaking && live.spoken) ||
    (done && (label || "已完成")) || (!acting && !notice?.done && label)

  return (
    <div ref={bar} data-slot="command-capsule" tabIndex={-1} className="group/capsule relative mx-auto max-w-xs outline-none">
      <IridescentFrame phase={phase} className={cn("pointer-events-auto w-full", !ask && !enrolling && "rounded-full")} innerClassName="p-1">
        {enrolling && (
          <div className="flex items-center justify-between gap-1 border-b py-1 pr-1 pl-3">
            <span role="status" className="text-xs">请自然说一句 3 秒左右的话，锁定你的声音…</span>
            <Button size="xs" variant="ghost" aria-label="取消声纹录入" onClick={live.toggleVoiceprint}>取消</Button>
          </div>
        )}
        {ask && (
          <div role="group" aria-label={clarify ? "Clarification" : "Confirm action"}
            className="flex min-w-0 basis-full flex-wrap items-center gap-2 border-b p-2">
            <div className="min-w-32 flex-1">
              <p role="status" className="max-h-[25dvh] overflow-y-auto text-sm wrap-anywhere">{ask.text}</p>
              <p className="mt-1 text-xs text-muted-foreground">{clarify ? "直接说出或输入回答" : "说「确认」或「取消」"}</p>
            </div>
            {clarify ? (
              <Button size="icon-sm" variant="ghost" aria-label="Dismiss question" onClick={() => live.interrupt("esc")}>×</Button>
            ) : (
              <>
                <Button size="sm" variant="ghost" onClick={() => live.confirm(false)}>取消</Button>
                <Button size="sm" onClick={() => live.confirm(true)}>确认</Button>
              </>
            )}
          </div>
        )}
        <div className="flex items-center gap-1 pl-3">
          <div className="flex min-w-0 flex-1 items-center gap-2">
            {done && <Check className="size-4 shrink-0 text-brand" />}
            <div className="relative min-w-0 flex-1">
              <input aria-label="Live command" placeholder={placeholder} value={live.active ? draft : ""}
                disabled={!live.active} enterKeyHint="send" autoComplete="off"
                className={cn("h-9 w-full bg-transparent text-sm outline-none placeholder:text-muted-foreground",
                  live.active && caption && "placeholder:text-transparent")}
                onFocus={() => interact("focused")} onBlur={() => interact()}
                onChange={event => { setDraft(event.target.value); interact("typing") }}
                onKeyDown={event => {
                  if (event.key !== "Enter" || event.nativeEvent.isComposing || !draft.trim()) return
                  event.preventDefault()
                  live.sendUtterance(draft)
                  setDraft("")
                  event.currentTarget.blur()
                }} />
              {!draft && caption && <span role="status" className={!live.active ? "sr-only" : cn(
                "pointer-events-none absolute inset-x-0 top-1/2 -translate-y-1/2 truncate text-sm",
                live.error && "text-destructive", done && "text-muted-foreground",
              )}>{caption}</span>}
            </div>
          </div>
          {(acting || listening || speaking) && <Waveform level={live.level} speaking={speaking} />}
          <div className={cn("flex shrink-0 items-center gap-1",
            acting && "overflow-hidden group-focus-within/capsule:w-auto group-hover/capsule:w-auto [@media(hover:hover)]:w-0")}>
            <Button size="icon-sm" variant={listening ? "default" : "ghost"} className="rounded-full"
              aria-label="Live Voice" aria-pressed={listening} disabled={!live.active}
              title={listening ? status + " · Mute microphone" : live.micActivated ? "Live Voice · Hold Space to talk" : "Live Voice"} onClick={event => {
                if (listening && event.detail) bar.current?.focus()
                live.toggleMute()
              }}>
              {listening ? <Mic /> : <MicOff />}
            </Button>
            {voiceprint.available && <VoiceprintLock live={live} />}
            <Button size="icon-sm" variant="ghost" className="rounded-full text-muted-foreground" disabled={!live.active}
              aria-label={output} title={output} aria-pressed={live.voiceOut} onClick={live.toggleVoiceOut}>
              {live.voiceOut ? <Volume2 /> : <VolumeX />}
            </Button>
            <span className="h-4 w-px bg-border" />
            <Button size="icon-sm" variant={chat ? "secondary" : "ghost"} className="rounded-full text-muted-foreground"
              aria-label="Chat" title="Chat" aria-expanded={chat} onClick={toggleChat}><MessageSquare /></Button>
          </div>
          {(acting || speaking) && <Button size="icon-sm" className="rounded-full bg-foreground text-background hover:bg-foreground/90"
            aria-label="Stop action" title="Stop action" onClick={() => live.interrupt("stop")}>
            <Square className="size-3 fill-current" />
          </Button>}
        </div>
      </IridescentFrame>
      {acting && <div role="status" title={step}
        className="absolute top-full left-1/2 mt-2 max-w-full -translate-x-1/2 truncate rounded-full border bg-card/95 px-3 py-1.5 text-xs text-card-foreground shadow-md">
        {step}
      </div>}
    </div>
  )
}
