import { useLayoutEffect, useRef } from "react"
import { phaseDuration, playMotion, type VisualPhase } from "./iridescent-frame"

const depth = "clamp(24px, 5vmin, 64px)"
const edges = [
  { side: "bottom", inward: "top", period: 9800, start: 0, end: 0.43, gather: 0.57, finish: 1 },
  { side: "left", inward: "right", period: 12100, start: 0.28, end: 0.82, gather: 0.23, finish: 0.78 },
  { side: "right", inward: "left", period: 13700, start: 0.30, end: 0.84, gather: 0.25, finish: 0.8 },
  { side: "top", inward: "bottom", period: 8600, start: 0.68, end: 1, gather: 0.09, finish: 0.44 },
] as const

// Taper the side strips where they meet the horizontal ones, avoiding bright seams at the corners.
const corners = `linear-gradient(transparent, #000a calc(${depth} * .22), black ${depth},
  black calc(100% - ${depth}), #000a calc(100% - ${depth} * .22), transparent)`

function Edge({ edge, phase }: { edge: typeof edges[number]; phase: VisualPhase }) {
  const { side, inward, period, start, end, gather, finish } = edge
  const vertical = side === "left" || side === "right"
  const reverse = side === "left" || side === "top"
  const axis = vertical ? "Y" : "X"
  const direction = vertical ? "bottom" : "right"
  const origin = side === "top" ? "top" : "bottom"
  const wave = useRef<HTMLDivElement>(null)
  const wash = useRef<HTMLDivElement>(null)
  const entrance = useRef<{ until: number; stop?: () => void }>(undefined)
  const fade = `linear-gradient(to ${inward}, black, #000b 12%, #0005 34%, #0001 70%, transparent)`
  const colors = reverse ? "#ffa4c9, #ad82ff 32%, #67caff 59%, #818cff 80%, #ff9fc8"
    : "#73dfff, #808aff 24%, #bc85ff 47%, #ff97bf 71%, #78d7ff"
  const accent = vertical ? "100% 16%" : "16% 100%"
  const peach = vertical ? "50% 77%" : "77% 50%"
  const ice = vertical ? "50% 25%" : "25% 50%"

  // Keep the long-running currents independent of the short entrance and exit.
  useLayoutEffect(() => playMotion(() => {
    const drift = `translate${axis}(-36%)`
    const alternate = { direction: "alternate", iterations: Infinity, easing: "ease-in-out" } as const
    return [
      wash.current!.animate({ transform: reverse ? [drift, "none"] : ["none", drift] },
        { ...alternate, duration: period, delay: -period * gather }),
      wash.current!.animate({ opacity: [0.78, 1] },
        { ...alternate, duration: 2250, delay: -period }),
    ]
  }), [axis, period, reverse, gather])

  // If a reply arrives mid-launch, let the wave reach the top before it recedes.
  useLayoutEffect(() => () => entrance.current?.stop?.(), [])
  useLayoutEffect(() => {
    if (phase !== "completing") {
      entrance.current?.stop?.()
      entrance.current = undefined
    }
    if (phase === "working") return
    const contracted = side === "bottom" ? "scaleX(.04)" : "scaleY(.04)"
    const hidden = { opacity: 0, transform: contracted }
    const lit = { opacity: 0.84, transform: "none" }
    if (phase === "launching") {
      const stop = playMotion(() => [wave.current!.animate([
        { ...hidden, offset: 0 }, { ...hidden, offset: start, easing: "ease-out" },
        { opacity: 0.96, transform: "none", offset: end },
        lit,
      ], { duration: phaseDuration.launching })])
      entrance.current = { until: performance.now() + phaseDuration.launching, stop }
    }
    if (phase === "completing") {
      const delay = Math.max(0, (entrance.current?.until ?? 0) - performance.now())
      const duration = phaseDuration.completing - delay
      return playMotion(() => [wave.current!.animate([
        lit, { opacity: 0.93, offset: 180 / duration },
        { ...lit, offset: Math.max(gather, 180 / duration), easing: "ease-in-out" },
        { ...hidden, offset: finish }, hidden,
      ], { delay, duration, fill: "forwards" })])
    }
  }, [phase, side, start, end, gather, finish])

  return (
    <div data-edge={side} className="absolute overflow-hidden" style={{
      [side]: 0, ...(vertical ? { height: "100%", width: depth } : { width: "100%", height: depth }),
      maskImage: vertical ? `${fade}, ${corners}` : fade, maskComposite: "intersect",
    }}>
      <div ref={wave} className="absolute overflow-hidden" style={{
        inset: vertical ? "-10% 0" : "0 -10%", transformOrigin: origin, opacity: 0.84,
        maskImage: `linear-gradient(to ${direction}, transparent, black 8%, black 92%, transparent)`,
      }}>
        <div ref={wash} style={{
          width: vertical ? "100%" : "160%", height: vertical ? "160%" : "100%",
          background: `radial-gradient(ellipse ${accent} at ${ice}, #a6f6ff, transparent),
            radial-gradient(ellipse ${accent} at ${peach}, #ffc48d, transparent),
            linear-gradient(to ${direction}, ${colors})`,
        }} />
      </div>
    </div>
  )
}

export function IridescentViewport({ phase }: { phase: VisualPhase }) {
  const active = phase === "launching" || phase === "working" || phase === "completing"
  return (
    <div data-slot="iridescent-viewport" data-phase={phase} aria-hidden="true"
      className="pointer-events-none absolute inset-0 overflow-hidden">
      {active && edges.map(edge => <Edge key={edge.side} edge={edge} phase={phase} />)}
    </div>
  )
}
