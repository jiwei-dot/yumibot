import { useLayoutEffect, useRef, type ReactNode } from "react"
import { cn } from "@/lib/utils"

export type VisualPhase = "ready" | "focused" | "composing" | "typing" | "launching" | "working" | "completing" | "waiting" | "offline"
export const phaseDuration = { launching: 580, completing: 2200 }

interface Props {
  phase: VisualPhase
  className?: string
  innerClassName?: string
  children: ReactNode
}

// Keep static styles as the reduced-motion fallback, including when the preference changes mid-turn.
export function playMotion(start: () => Animation[]) {
  if (!Element.prototype.animate) return
  const preference = matchMedia("(prefers-reduced-motion: reduce)")
  let animations: Animation[] = []
  function update() {
    animations.forEach(animation => animation.cancel())
    animations = preference.matches ? [] : start()
  }
  update()
  preference.addEventListener("change", update)
  return () => {
    preference.removeEventListener("change", update)
    animations.forEach(animation => animation.cancel())
  }
}

const spectrum = `conic-gradient(from -30deg,
  #38BDF8, #aafaff 5%, #38BDF8 10%, #4F8BFF 21%, #5444d69c 31%,
  #A855F7 40%, #f5baff 46%, #F472B6 54%, #e934865e 64%,
  #FB923C 74%, #ffe0ad 78%, #fb8198 83%, #5464dc96 92%, #38BDF8)`
const pearl = "linear-gradient(110deg, transparent 18%, #bfb3ff66 38%, white 50%, #b5deff70 62%, transparent 82%)"
const mist = "linear-gradient(110deg, #a1e8ee99, #c6b4ffb3 45%, #ffc0da99 75%, #ffdaae80)"

// Size the rotating square to its own container's diagonal, including an expanded Pill.
export function Spectrum({ phase, offset = 0 }: { phase: VisualPhase; offset?: number }) {
  const disk = useRef<HTMLDivElement>(null)
  const angle = useRef(offset)
  const finishing = phase === "completing"
  const duration = phase === "launching" ? 1800 : phase === "typing" ? 6000 :
    phase === "composing" ? 14000 : finishing ? 1600 : 4200

  useLayoutEffect(() => {
    const travel = finishing ? 80 : 360
    let rotation: Animation | undefined
    const stop = playMotion(() => {
      rotation = disk.current!.animate([
        { transform: `rotate(${angle.current}deg)` },
        { transform: `rotate(${angle.current + travel}deg)` },
      ], finishing ? { duration, easing: "ease-out", fill: "forwards" } : { duration, iterations: Infinity, easing: "linear" })
      return [rotation]
    })
    return () => {
      // Change speed without snapping back to the first color.
      const progress = rotation?.effect?.getComputedTiming().progress ?? 0
      angle.current = (angle.current + travel * progress) % 360
      stop?.()
    }
  }, [duration, finishing])

  return (
    <div className="absolute inset-0 overflow-hidden rounded-[inherit] [container-type:size]">
      <div ref={disk} className="absolute top-1/2 left-1/2 aspect-square w-[160vmax] -translate-1/2"
        style={{ width: "hypot(100cqw, 100cqh)", background: spectrum, transform: `rotate(${offset}deg)` }} />
    </div>
  )
}

function Halo({ phase }: Pick<Props, "phase">) {
  const glow = useRef<HTMLDivElement>(null)
  const waiting = phase === "waiting"
  const focused = phase === "focused"
  useLayoutEffect(() => {
    if (phase === "focused") return playMotion(() => [glow.current!.animate(
      { opacity: [0, 0.25] }, { duration: 180, easing: "ease-out" },
    )])
    if (phase === "launching") return playMotion(() => [glow.current!.animate([
      { opacity: 0.4, transform: "scale(.97)" },
      { opacity: 0.95, transform: "translateY(-5px) scale(1.025, 1.14)", offset: 0.43 },
      { opacity: 0.62, transform: "none" },
    ], { duration: phaseDuration.launching, easing: "ease-in-out" })])
    if (phase === "working" || phase === "waiting") return playMotion(() => [glow.current!.animate(
      { opacity: phase === "waiting" ? [0.28, 0.5] : [0.62, 0.88] },
      { duration: 1600, direction: "alternate", iterations: Infinity, easing: "ease-in-out" },
    )])
    if (phase === "completing") return playMotion(() => [glow.current!.animate([
      { opacity: 0.68 }, { opacity: 0.76, offset: 0.1 }, { opacity: 0 },
    ], { duration: phaseDuration.completing, fill: "forwards" })])
  }, [phase])

  return (
    <div aria-hidden="true" ref={glow}
      className={cn("pointer-events-none absolute -inset-1 -z-10 rounded-[inherit] blur-[14px] motion-safe:transition-opacity motion-safe:duration-300",
        focused ? "translate-y-1 opacity-25" : waiting ? "opacity-40" : phase === "typing" ? "opacity-55" :
          phase === "composing" || phase === "completing" ? "opacity-25" : "opacity-65")}
      style={{ background: focused ? mist : waiting ? "linear-gradient(115deg, #ffbd59, #ffa783)" : undefined }}>
      {!focused && !waiting && <Spectrum key={phase === "typing" || phase === "composing" ? "draft" : "turn"} phase={phase} />}
    </div>
  )
}

export function IridescentFrame({ phase, className, innerClassName, children }: Props) {
  const working = phase === "working" || phase === "launching"
  const tone = working ? "working" : phase === "waiting" || phase === "offline" ? phase : "ready"
  const sheen = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    if (phase !== "completing") return
    return playMotion(() => [sheen.current!.animate([
      { transform: "translateX(-100%)", opacity: 0 },
      { opacity: 0.2, offset: 0.4 },
      { transform: "translateX(100%)", opacity: 0 },
    ], { duration: phaseDuration.completing, easing: "ease-in-out" })])
  }, [phase])

  return (
    <div data-slot="iridescent-frame" data-phase={phase} data-tone={tone}
      className={cn("relative isolate rounded-3xl",
        "shadow-[0_2px_6px_rgb(0_0_0/0.06),0_12px_36px_-6px_rgb(0_0_0/0.12)]",
        "dark:shadow-[0_2px_6px_rgb(0_0_0/0.2),0_14px_40px_-6px_rgb(0_0_0/0.32)]", className)}>
      {phase !== "offline" && phase !== "ready" && <Halo phase={phase} />}
      <div className={cn("relative overflow-hidden rounded-[inherit] border bg-card text-card-foreground",
        phase === "offline" ? "border-destructive/55" : "border-border/90 dark:border-white/12", innerClassName)}>
        <div aria-hidden="true" className={cn("pointer-events-none absolute inset-0 rounded-[inherit]",
          phase !== "ready" && phase !== "offline" && "motion-safe:transition-opacity motion-safe:duration-300",
          working || phase === "typing" ? "opacity-100" : phase === "composing" ? "opacity-50" : "opacity-0")}
          style={{ boxShadow: "inset 0 0 12px #8b91ff26, inset 0 -3px 10px #76ceff14" }} />
        {phase === "completing" && <div ref={sheen} aria-hidden="true" style={{ background: pearl }}
          className="pointer-events-none absolute inset-0 opacity-0" />}
        <div className="relative">{children}</div>
      </div>
    </div>
  )
}
