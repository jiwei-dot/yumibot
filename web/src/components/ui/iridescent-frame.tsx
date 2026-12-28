import { useLayoutEffect, useRef, type ReactNode } from "react"
import { cn } from "@/lib/utils"

export type VisualPhase = "ready" | "focused" | "composing" | "typing" | "launching" | "working" | "completing" | "waiting" | "offline"
export const phaseDuration = { launching: 520, completing: 2200 }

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

const cool = "linear-gradient(105deg, #7dcfff, #749eff 35%, #a28afb 67%, #83dfff)"
const spectrum = "linear-gradient(108deg, #7edcff, #8994ff 22%, #c29bff 42%, #ff9dc7 66%, #ffc3a3 78%, #80bcff)"
const pearl = "linear-gradient(110deg, transparent 18%, #bfb3ff66 38%, white 50%, #b5deff70 62%, transparent 82%)"

function Halo({ phase }: Pick<Props, "phase">) {
  const glow = useRef<HTMLDivElement>(null)
  const active = phase === "working" || phase === "launching"
  const waiting = phase === "waiting"
  const finishing = phase === "completing"
  const listening = phase === "typing" || phase === "composing" || phase === "focused"
  useLayoutEffect(() => {
    if (phase === "launching") return playMotion(() => [glow.current!.animate([
      { opacity: 0.3, transform: "scale(.97)" },
      { opacity: 0.78, transform: "translateY(-5px) scale(1.025, 1.14)", offset: 0.43 },
      { opacity: 0.48, transform: "none" },
    ], { duration: phaseDuration.launching, easing: "ease-in-out" })])
    if (phase === "completing") return playMotion(() => [glow.current!.animate([
      { opacity: 0.5 }, { opacity: 0.56, offset: 0.08 }, { opacity: 0 },
    ], { duration: phaseDuration.completing, fill: "forwards" })])
  }, [phase])

  return (
    <div aria-hidden="true" className="pointer-events-none absolute -inset-1 -z-10 rounded-[inherit]">
      <div style={{ background: phase === "focused" ? "#81caff" : cool }}
        className={cn("absolute inset-0 rounded-[inherit] blur-[14px] motion-safe:transition-opacity motion-reduce:transition-none",
          phase === "focused" ? "translate-y-1 opacity-25 duration-[180ms]" :
            phase === "typing" ? "opacity-45 duration-300" : listening ? "opacity-20 duration-500" : "opacity-0 duration-300")} />
      <div ref={glow} style={{ background: waiting ? "linear-gradient(115deg, #ffbd59, #ffa783)" : finishing ? "#ccc2ff" : spectrum }}
        className={cn("absolute inset-0 rounded-[inherit] blur-[16px]",
          active ? "opacity-[0.48]" : waiting ? "opacity-35" : finishing ? "opacity-20" : "opacity-0")} />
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
      {phase !== "offline" && <Halo phase={phase} />}
      <div className={cn("relative overflow-hidden rounded-[inherit] border bg-card text-card-foreground",
        phase === "offline" ? "border-destructive/55" : "border-border/90 dark:border-white/12", innerClassName)}>
        <div aria-hidden="true" className={cn("pointer-events-none absolute inset-0 rounded-[inherit] motion-safe:transition-opacity motion-safe:duration-300",
          working || phase === "typing" ? "opacity-100" : phase === "composing" ? "opacity-50" : "opacity-0")}
          style={{ boxShadow: "inset 0 0 12px #8b91ff26, inset 0 -3px 10px #76ceff14" }} />
        {phase === "completing" && <div ref={sheen} aria-hidden="true" style={{ background: pearl }}
          className="pointer-events-none absolute inset-0 opacity-0" />}
        <div className="relative">{children}</div>
      </div>
    </div>
  )
}
