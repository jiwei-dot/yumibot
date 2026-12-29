import { useLayoutEffect, useRef } from "react"
import { phaseDuration, playMotion, Spectrum, type VisualPhase } from "./iridescent-frame"

const ribbon = "linear-gradient(black 0 0) content-box, linear-gradient(black 0 0)"
const depth = "clamp(24px, 5vmin, 44px)"
// Union the four feathered masks over one continuous color field. All four reach zero inside the band.
const bloom = ["top", "right", "bottom", "left"].map(side =>
  `linear-gradient(to ${side}, transparent calc(100% - ${depth}), #0002 calc(100% - ${depth} * .75),
    #0007 calc(100% - ${depth} * .5), #000d calc(100% - ${depth} * .25), black calc(100% - 4px))`,
).join(", ")
const waveMask = "radial-gradient(ellipse closest-side, transparent 25%, black 85%)"

function Lighting({ phase }: { phase: VisualPhase }) {
  const edges = useRef<HTMLDivElement>(null)
  const halo = useRef<HTMLDivElement>(null)
  const wave = useRef<HTMLDivElement>(null)
  const entrance = useRef<{ until: number; stop?: () => void }>(undefined)

  useLayoutEffect(() => playMotion(() => [halo.current!.animate(
    { opacity: [0.45, 0.85] }, { duration: 1600, direction: "alternate", iterations: Infinity, easing: "ease-in-out" },
  )]), [])

  // Keep the wave alive for a fast reply, then let the ribbon and bloom recede together.
  useLayoutEffect(() => () => entrance.current?.stop?.(), [])
  useLayoutEffect(() => {
    if (phase === "completing") {
      const delay = Math.max(0, (entrance.current?.until ?? 0) - performance.now())
      return playMotion(() => [edges.current!.animate([
        { opacity: 0.86 }, { opacity: 0.99, offset: 220 / 1620, easing: "ease-in-out" }, { opacity: 0 },
      ], { delay, duration: 1620, fill: "forwards" })])
    }
    entrance.current?.stop?.()
    entrance.current = undefined
    if (phase !== "launching") return
    const duration = phaseDuration.launching
    const stop = playMotion(() => [
      wave.current!.animate([
        { transform: "scale(.15)", opacity: 0 },
        { opacity: 0.42, offset: 0.4 },
        { transform: "scale(1.65)", opacity: 0 },
      ], { duration, easing: "ease-out" }),
      edges.current!.animate([
        { opacity: 0 }, { opacity: 0.15, offset: 0.25 }, { opacity: 1, offset: 0.8 }, { opacity: 0.86 },
      ], { duration }),
    ])
    entrance.current = { until: performance.now() + duration, stop }
  }, [phase])

  return (
    <>
      <div ref={edges} className="absolute inset-0 opacity-[0.86]">
        <div ref={halo} className="absolute inset-0 opacity-65" style={{ WebkitMaskImage: bloom, maskImage: bloom }}>
          <Spectrum phase={phase} offset={-12} />
        </div>
        {/* Blur the masked ribbon from outside so the mask doesn't clip the feathering. */}
        <div className="absolute inset-0 blur-[2px]">
          <div className="absolute inset-0 p-[3px]" style={{
            WebkitMask: ribbon, mask: ribbon, WebkitMaskComposite: "xor", maskComposite: "exclude",
          }}>
            <Spectrum phase={phase} />
          </div>
        </div>
      </div>
      {phase !== "working" && <div className="absolute inset-0" style={{ WebkitMaskImage: waveMask, maskImage: waveMask }}>
        <div ref={wave} className="absolute -left-1/2 size-[200%] opacity-0" style={{
          top: "calc(-1 * (env(safe-area-inset-bottom, 0px) + clamp(3rem, 6dvh, 3.75rem) + 3rem))",
          background: `radial-gradient(ellipse closest-side, transparent 46%, #a855f755 56%,
            #f472b6aa 63%, #80efff 69%, #4f8bff88 73%, transparent 84%)`,
        }} />
      </div>}
    </>
  )
}

export function IridescentViewport({ phase }: { phase: VisualPhase }) {
  const active = phase === "launching" || phase === "working" || phase === "completing"
  return (
    <div data-slot="iridescent-viewport" data-phase={phase} aria-hidden="true"
      className="pointer-events-none absolute inset-0 z-10 overflow-hidden">
      {phase === "waiting" && <div className="absolute inset-0 bg-amber-400/30" style={{ WebkitMaskImage: bloom, maskImage: bloom }} />}
      {active && <Lighting phase={phase} />}
    </div>
  )
}
