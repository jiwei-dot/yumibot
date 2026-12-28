import type { CSSProperties, ReactNode } from "react"
import { cn } from "@/lib/utils"

export type IridescentTone = "ready" | "working" | "waiting" | "offline"

interface Props {
  tone: IridescentTone
  className?: string
  innerClassName?: string
  children: ReactNode
}

// Asymmetric luminous crests with soft translucent valleys create organic traveling waves,
// rather than an evenly lit mechanical spinner.
const wavePrimary =
  "conic-gradient(from 0deg, #60A5FA 0deg, #A855F7 52deg, #EC4899 108deg, rgba(236,72,153,0.22) 158deg, #38BDF8 212deg, #818CF8 264deg, #FB7185 316deg, #60A5FA 360deg)"

const waveCounter =
  "conic-gradient(from 140deg, rgba(56,189,248,0.18) 0deg, #38BDF8 58deg, #F472B6 132deg, rgba(168,85,247,0.16) 196deg, #FB923C 256deg, #6366F1 314deg, rgba(56,189,248,0.18) 360deg)"

const warmWave =
  "conic-gradient(from 25deg, #F59E0B 0deg, #FB923C 86deg, #F472B6 172deg, rgba(251,146,60,0.38) 252deg, #FBBF24 316deg, #F59E0B 360deg)"

const haloGlow =
  "conic-gradient(from 20deg, #38BDF8 0deg, #6366F1 84deg, #EC4899 168deg, #FB7185 240deg, #F59E0B 300deg, #38BDF8 360deg)"

const diskSize: CSSProperties = { width: "calc(hypot(100cqw, 100cqh) + 12px)" }

const primaryMotion: Record<IridescentTone, string> = {
  ready: "opacity-75 group-focus-within/iridescent:opacity-100 motion-safe:animate-spin [animation-duration:18s] group-focus-within/iridescent:[animation-duration:7s]",
  working: "opacity-100 will-change-transform motion-safe:animate-spin [animation-duration:3.8s]",
  waiting: "opacity-95 motion-safe:animate-spin [animation-duration:12s]",
  offline: "opacity-0",
}

const counterMotion: Record<IridescentTone, string> = {
  ready: "opacity-45 group-focus-within/iridescent:opacity-80 motion-safe:animate-[spin-rev_25s_linear_infinite] group-focus-within/iridescent:[animation-duration:11s]",
  working: "opacity-90 will-change-transform motion-safe:animate-[spin-rev_6.1s_linear_infinite]",
  waiting: "opacity-70 motion-safe:animate-[spin-rev_17s_linear_infinite]",
  offline: "opacity-0",
}

// Intensity caps live on the wrapper so the inner breathe keyframe modulates smoothly inside each state's ceiling.
const haloCap: Record<IridescentTone, string> = {
  ready: "opacity-35 group-focus-within/iridescent:opacity-65",
  working: "opacity-85",
  waiting: "opacity-75",
  offline: "opacity-0",
}

const breathPace: Record<IridescentTone, string> = {
  ready: "motion-safe:animate-[breathe_6.4s_ease-in-out_infinite]",
  working: "will-change-transform motion-safe:animate-[breathe_2.9s_ease-in-out_infinite]",
  waiting: "motion-safe:animate-[breathe_2.6s_ease-in-out_infinite]",
  offline: "",
}

const innerCap: Record<IridescentTone, string> = {
  ready: "opacity-[0.04] group-focus-within/iridescent:opacity-[0.09]",
  working: "opacity-[0.14]",
  waiting: "opacity-[0.12]",
  offline: "opacity-0",
}

export function IridescentFrame({ tone, className, innerClassName, children }: Props) {
  const offline = tone === "offline"
  const waiting = tone === "waiting"
  const outerGradient = waiting ? warmWave : haloGlow
  return (
    <div data-slot="iridescent-frame" data-tone={tone}
      className={cn(
        "group/iridescent relative isolate rounded-3xl p-[2.5px]",
        "shadow-[0_20px_50px_-12px_rgba(0,0,0,0.56),0_4px_16px_-2px_rgba(0,0,0,0.34)]",
        "focus-within:ring-2 focus-within:ring-ring/45 focus-within:ring-offset-1 focus-within:ring-offset-background/40",
        className,
      )}>
      {/* Breathing outer aura: intensity capped by wrapper, organic inhale/exhale on GPU compositor. */}
      {!offline && (
        <div aria-hidden="true"
          className={cn("pointer-events-none absolute -inset-2 -z-10 transition-opacity duration-500", haloCap[tone])}>
          <div className={cn("size-full overflow-hidden rounded-[calc(1.5rem+0.5rem)] blur-xl motion-reduce:animate-none", breathPace[tone])}>
            <div className="flex size-full items-center justify-center">
              <div style={{ backgroundImage: outerGradient }}
                className={cn(
                  "aspect-square w-[160%] shrink-0 motion-reduce:animate-none",
                  tone === "working" ? "motion-safe:animate-spin [animation-duration:7.5s]" : "motion-safe:animate-spin [animation-duration:22s]",
                )} />
            </div>
          </div>
        </div>
      )}
      {/* Clipped iridescent perimeter: two incommensurate counter-flowing waves create organic Apple Intelligence swells. */}
      <div aria-hidden="true"
        className="pointer-events-none absolute inset-0 flex items-center justify-center overflow-hidden rounded-[inherit] [contain:layout_paint] [container-type:size]">
        {offline ? (
          <div className="size-full bg-destructive/65" />
        ) : (
          <>
            <div style={{ ...diskSize, backgroundImage: waiting ? warmWave : wavePrimary }}
              className={cn("absolute aspect-square w-[150%] transition-opacity duration-500 motion-reduce:animate-none", primaryMotion[tone])} />
            <div style={{ ...diskSize, backgroundImage: waiting ? warmWave : waveCounter }}
              className={cn("absolute aspect-square w-[150%] mix-blend-screen transition-opacity duration-500 motion-reduce:animate-none", counterMotion[tone])} />
          </>
        )}
      </div>
      {/* Solid themed card keeps text WCAG-crisp over any desktop, with whisper-soft inward breathing glow. */}
      <div className={cn(
        "relative overflow-hidden rounded-[calc(1.5rem-2.5px)] bg-card text-card-foreground ring-1 ring-inset ring-white/30 dark:ring-white/12",
        innerClassName,
      )}>
        {!offline && (
          <div aria-hidden="true" className={cn("pointer-events-none absolute inset-0 transition-opacity duration-500", innerCap[tone])}>
            <div style={{ backgroundImage: outerGradient }}
              className={cn("size-full rounded-[inherit] blur-md motion-reduce:animate-none", breathPace[tone])} />
          </div>
        )}
        <div className="relative">{children}</div>
      </div>
    </div>
  )
}
