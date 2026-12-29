import { useLayoutEffect, useRef } from "react"
import { X } from "lucide-react"
import { playMotion } from "./iridescent-frame"
import { SkydiveCallout, type Anchor } from "./skydive-reply"

const ink = { blue: "#1D8BF8", orange: "#F59E0B", green: "#22C55E", red: "#EF4444" }
interface Mark {
  id: string
  kind: "box" | "circle" | "line" | "arrow" | "callout"
  color?: keyof typeof ink
  box?: [number, number, number, number]
  from?: [number, number]
  to?: [number, number]
  anchor?: Anchor
  text?: string
}
interface Props {
  width: number
  height: number
  items: Mark[]
  dismiss?: () => void
}

function stroke(item: Mark, width: number, height: number) {
  let seed = 17
  for (const letter of item.id) seed = Math.imul(31, seed) + letter.charCodeAt(0)
  const variation = () => {
    seed = Math.imul(1664525, seed) + 1013904223 | 0
    return seed / 2147483648
  }
  const { kind, box, from, to } = item
  if (box && (kind === "box" || kind === "circle")) {
    const x = box[0] * width / 1000, y = box[1] * height / 1000
    const w = (box[2] - box[0]) * width / 1000, h = (box[3] - box[1]) * height / 1000
    if (w <= 0 || h <= 0) return ""
    const wobble = Math.min(w, h, 120) * 0.035
    const p = (u: number, v: number) => `${x + u * w + variation() * wobble} ${y + v * h + variation() * wobble}`
    if (kind === "circle") {
      // A long, narrow lasso hugs a line of text more closely than a geometric ellipse.
      const r = Math.min(0.46, h * 0.62 / w)
      const c = (1 + r) / 3
      return `M${p(r, 0)} C${p(c, -0.02)} ${p(1-c, 0.02)} ${p(1-r, 0)}
        C${p(1+r*0.32, 0)} ${p(1+r*0.32, 1)} ${p(1-r, 1)}
        C${p(1-c, 1.02)} ${p(c, 1)} ${p(r, 1)}
        C${p(-r*0.32, 1)} ${p(-r*0.32, 0.03)} ${p(r+0.015, 0)}`
    }
    const r = Math.min(0.21, h * 0.24 / w)
    return `M${p(r*0.24, 0.025)} C${p(0.31, 0)} ${p(0.78, -0.035)} ${p(1-r, 0.02)}
      C${p(1+r*0.24, 0.035)} ${p(1+r*0.37, 0.94)} ${p(1-r*0.8, 0.97)}
      C${p(0.65, 1)} ${p(0.19, 1.04)} ${p(r*0.4, 0.98)}
      Q${p(0, 0.97)} ${p(0, 0.88)} Q${p(0, 0.53)} ${p(r*0.24, 0.02)}`
  }
  if (!from || !to) return ""
  const x = from[0] * width / 1000, y = from[1] * height / 1000
  const a = to[0] * width / 1000, b = to[1] * height / 1000
  const dx = a - x, dy = b - y, length = Math.hypot(dx, dy)
  if (!length) return ""
  const bend = (0.07 + variation() * 0.035) * Math.min(1, 300 / length)
  const cx = x + dx * 0.53 - dy * bend, cy = y + dy * 0.53 + dx * bend
  const shaft = `M${x} ${y} Q${cx} ${cy} ${a} ${b}`
  if (kind === "line") return shaft
  const angle = Math.atan2(cy - b, cx - a)
  const wing = Math.min(26, length * 0.32, 12 + length * 0.06)
  const arm = (offset: number, size: number) =>
    `${a + wing * size * Math.cos(angle + offset)} ${b + wing * size * Math.sin(angle + offset)}`
  return `${shaft} M${arm(-0.52, 1)} Q${arm(-0.45, 0.42)} ${a} ${b} Q${arm(0.41, 0.56)} ${arm(0.54, 0.93)}`
}

function PenStroke({ path, color }: { path: string; color: string }) {
  const ref = useRef<SVGPathElement>(null)
  useLayoutEffect(() => playMotion(() => [ref.current!.animate(
    { strokeDashoffset: [1, 0] }, { duration: 460, easing: "ease-out" },
  )]), [])
  return <path ref={ref} d={path} fill="none" stroke={color} strokeWidth="2.2" vectorEffect="non-scaling-stroke"
    strokeLinecap="round" strokeLinejoin="round" pathLength="1" strokeDasharray="1" />
}

export function SkydiveCanvas({ width, height, items, dismiss }: Props) {
  const points = items.flatMap(item => item.box ?? item.anchor ?? [...(item.from ?? []), ...(item.to ?? [])])
  const right = Math.max(...points.filter((_, i) => i % 2 === 0)) * width / 1000
  const top = Math.min(...points.filter((_, i) => i % 2 === 1)) * height / 1000
  return (
    <>
      <svg aria-hidden="true" className="pointer-events-none absolute inset-0 size-full overflow-visible">
        {items.map(item => item.kind !== "callout" && <PenStroke key={item.id}
          path={stroke(item, width, height)} color={ink[item.color ?? "blue"]} />)}
      </svg>
      {items.map(item => item.kind === "callout" && item.text && item.anchor &&
        <SkydiveCallout key={item.id} text={item.text} anchor={item.anchor} />)}
      {dismiss && points.length > 0 && <button type="button" aria-label="Dismiss annotations" onClick={dismiss}
        style={{ left: Math.max(0, Math.min(width - 22, right + 1)), top: Math.max(0, Math.min(height - 22, top - 23)) }}
        className="pointer-events-auto absolute grid size-[22px] place-items-center rounded-full border border-black/10 bg-white text-black/80 shadow-sm hover:text-black">
        <X className="size-3.5" strokeWidth={2.4} />
      </button>}
    </>
  )
}
