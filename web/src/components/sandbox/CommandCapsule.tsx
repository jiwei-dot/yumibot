import { useEffect, useRef, useState } from "react"
import { Check, MessageSquare, Mic, MicOff, Square, Volume2, VolumeX } from "lucide-react"
import { Button } from "@/components/ui/button"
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

const promptKey = "yumibot.live.voiceprintPromptDismissed"

function useVoiceprintPrompt(enrolled: boolean) {
  const [dismissed, setDismissed] = useState(() => {
    try { return localStorage.getItem(promptKey) === "true" } catch { return false }
  })
  function dismiss() {
    setDismissed(true)
    try { localStorage.setItem(promptKey, "true") } catch { /* Storage may be disabled. */ }
  }
  useEffect(() => { if (enrolled) dismiss() }, [enrolled])
  return { dismissed, dismiss }
}

export function CommandCapsule({ live, phase, interact, done, chat, toggleChat }: Props) {
  const [draft, setDraft] = useState("")
  const bar = useRef<HTMLDivElement>(null)
  const listening = !live.muted || live.pushing
  const speaking = live.speaking || live.state === "speaking"
  const acting = working(live.state)
  const { ask, notice, listenState, voiceprint } = live
  const enrolling = voiceprint.available && voiceprint.enrolling
  const prompt = useVoiceprintPrompt(voiceprint.enrolled)
  const discover = live.active && voiceprint.available && !voiceprint.enrolled && !enrolling && listening && !ask && !prompt.dismissed
  const clarify = ask?.ask_kind === "clarify"
  const status = {
    off: "Talk or type", listening: live.pushing ? "按住说话" : live.browserASR ? "浏览器听写中" : "Talk or type",
    speech: "正在聆听…", decoding: "正在识别…", unavailable: "语音识别不可用",
  }[listenState]
  const placeholder = !live.active ? "正在重连云电脑…" : speaking ? "正在播报…" : status
  const output = live.voiceOut ? "Disable voice output" : "Enable voice output"
  const label = !enrolling && notice?.text?.replace(/^\s*\[?\d+\s*\/\s*\d+\]?\s+/, "")
  const step = label || live.hud?.label || notice?.goal || live.goal || "正在执行…"
  const caption = live.error || live.transcript || (speaking && live.spoken) ||
    (done && (label || "已完成")) || (!acting && !notice?.done && label)

  return (
    <div ref={bar} data-slot="command-capsule" tabIndex={-1} className="group/capsule relative mx-auto max-w-xs outline-none">
      <IridescentFrame phase={phase} className={cn("pointer-events-auto w-full", !ask && !enrolling && !discover && "rounded-full")} innerClassName="p-1">
        {discover && (
          <div className="flex items-center gap-1 border-b py-1 pr-1 pl-3 text-xs">
            <span className="flex-1 truncate text-muted-foreground">屏蔽周围人声 · 读一句话永久生效</span>
            <Button size="xs" variant="secondary" onClick={live.enrollVoiceprint}>设置</Button>
            <Button size="icon-xs" variant="ghost" aria-label="关闭声纹设置提示" onClick={prompt.dismiss}>×</Button>
          </div>
        )}
        {enrolling && (
          <div className="space-y-1 border-b px-3 py-2">
            <div className="flex items-center justify-between text-xs">
              <span>只需设置一次，请朗读：</span>
              <Button size="xs" variant="ghost" aria-label="取消声纹录入" onClick={live.toggleVoiceprint}>取消</Button>
            </div>
            <p className="text-sm font-medium">「你好小鱼，帮我打开今天的浏览器」</p>
            <p role="status" className="text-xs text-muted-foreground">{notice?.text || "正在聆听，读完自动完成…"}</p>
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
