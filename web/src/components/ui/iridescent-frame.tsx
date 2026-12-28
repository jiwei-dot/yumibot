import type { ReactNode } from "react"
import { cn } from "@/lib/utils"

export type IridescentTone = "ready" | "working" | "waiting" | "offline"

interface Props {
  tone: IridescentTone
  className?: string
  innerClassName?: string
  children: ReactNode
}

const spectrum =
  "conic-gradient(from 0deg, #5AC8FA 0deg, #3B82F6 62deg, #8B5CF6 128deg, #EC4899 194deg, #FB7185 248deg, #F59E0B 304deg, #5AC8FA 360deg)"

const warmSpectrum =
  "conic-gradient(from 30deg, #F59E0B 0deg, #FB923C 95deg, #F472B6 190deg, #FBBF24 285deg, #F59E0B 360deg)"

const ringMotion: Record<IridescentTone, string> = {
  ready: "opacity-80 group-focus-within/iridescent:opacity-100 motion-safe:animate-spin [animation-duration:14s] group-focus-within/iridescent:[animation-duration:6s]",
  working: "opacity-100 will-change-transform motion-safe:animate-spin [animation-duration:4s]",
  waiting: "opacity-95 motion-safe:animate-pulse [animation-duration:2.8s]",
  offline: "opacity-100",
}

const haloTone: Record<IridescentTone, string> = {
  ready: "opacity-25 group-focus-within/iridescent:opacity-45",
  working: "opacity-55",
  waiting: "opacity-45 motion-safe:animate-pulse [animation-duration:2.8s]",
  offline: "opacity-0",
}

export function IridescentFrame({ tone, className, innerClassName, children }: Props) {
  const gradient = tone === "waiting" ? warmSpectrum : spectrum
  const offline = tone === "offline"
  return (
    <div data-slot="iridescent-frame" data-tone={tone}
      className={cn(
        "group/iridescent relative isolate rounded-3xl p-[2px]",
        "shadow-[0_18px_46px_-12px_rgba(0,0,0,0.52),0_4px_14px_-2px_rgba(0,0,0,0.32)]",
        "focus-within:ring-2 focus-within:ring-ring/45 focus-within:ring-offset-1 focus-within:ring-offset-background/40",
        className,
      )}>
      {/* Ambient outer halo animates opacity only to keep GPU compositing cheap over live canvas. */}
      <div aria-hidden="true"
        style={offline ? undefined : { backgroundImage: gradient }}
        className={cn(
          "pointer-events-none absolute -inset-1 -z-10 rounded-[inherit] blur-md transition-opacity duration-300",
          haloTone[tone],
        )} />
      {/* Clipped 2px marquee rim sized by diagonal hypot() so corners never clip when expanded. */}
      <div aria-hidden="true"
        className="pointer-events-none absolute inset-0 overflow-hidden rounded-[inherit] [contain:layout_paint] [container-type:size]">
        {offline ? (
          <div className="size-full bg-destructive/65" />
        ) : (
          <div
            style={{ backgroundImage: gradient, width: "calc(hypot(100cqw, 100cqh) + 8px)" }}
            className={cn(
              "absolute top-1/2 left-1/2 aspect-square w-[150%] -translate-x-1/2 -translate-y-1/2 transition-opacity duration-300 motion-reduce:animate-none",
              ringMotion[tone],
            )} />
        )}
      </div>
      {/* Solid themed card guarantees WCAG contrast over pure-white or busy dark browser pages. */}
      <div className={cn(
        "relative rounded-[calc(1.5rem-2px)] bg-card text-card-foreground ring-1 ring-inset ring-white/25 dark:ring-white/12",
        innerClassName,
      )}>
        {children}
      </div>
    </div>
  )
}
