import { useLayoutEffect, useState } from "react"
import type { LiveServerEvent } from "@/api/liveTypes"
import { SkydiveCanvas } from "@/components/ui/skydive-canvas"
import { useCanvasBounds } from "./useCanvasBounds"

type Props = { hud: LiveServerEvent; canvas: HTMLCanvasElement | null }
const percent = (value: number) => value / 10 + "%"

export function DesktopHud({ hud, canvas }: Props) {
  const bounds = useCanvasBounds(canvas)
  const [pulse, setPulse] = useState(0)

  // Restart only the transient effects. The pointer keeps its position between events.
  useLayoutEffect(() => {
    setPulse(value => value + 1)
    const layer = bounds.ref.current!
    layer.style.opacity = "1"
    const timer = window.setTimeout(() => { layer.style.opacity = "0" }, 1550)
    return () => window.clearTimeout(timer)
  }, [hud])

  const { x = 0, y = 0, box, kind } = hud
  const point = { left: percent(x), top: percent(y) }
  const click = kind === "click" || kind === "double_click" || kind === "right_click"
  const drag = kind === "drag"
  // Box-only highlights can also have has_coords=true. Zero axes are omitted on the wire.
  const boxOnly = kind === "highlight" && box && !x && !y
  const pointed = !boxOnly && (hud.has_coords ?? (hud.x != null && hud.y != null))
  const destination = drag && pointed && (hud.has_coords || (hud.to_x != null && hud.to_y != null))
  return (
    <div {...bounds} data-slot="desktop-hud" aria-hidden="true"
      className="pointer-events-none absolute motion-safe:transition-opacity motion-safe:duration-200">
      {box && <SkydiveCanvas items={[{ id: "highlight", kind: "box", box }]} {...bounds.style} />}
      {destination && <svg data-slot="hud-drag" className="absolute inset-0 size-full text-primary">
        <line x1={point.left} y1={point.top} x2={percent(hud.to_x ?? 0)} y2={percent(hud.to_y ?? 0)}
          stroke="currentColor" strokeWidth="2" strokeDasharray="4 4" />
        <circle cx={percent(hud.to_x ?? 0)} cy={percent(hud.to_y ?? 0)} r="5" fill="currentColor" />
      </svg>}
      {pointed && click && <div key={pulse} data-slot="hud-ripple" style={point}
        className="absolute size-7 -translate-1/2 rounded-full border-2 border-primary/80 bg-primary/20 motion-safe:animate-ping motion-safe:[animation-iteration-count:1] motion-safe:[animation-fill-mode:forwards]" />}
      {pointed && <div data-slot="hud-cursor" style={point}
        className="absolute motion-safe:transition-[left,top] motion-safe:duration-300 ease-out">
        <svg width="22" height="22" viewBox="0 0 22 22" className="absolute -top-px -left-px fill-black stroke-white drop-shadow-sm">
          <path d="M1.5 5 Q.6 .6 5 1.5 L18 6 Q22 8 18 11 L13 12.5 11 18 Q8 22 6 18Z" strokeWidth="1.5" strokeLinejoin="round" />
        </svg>
      </div>}
    </div>
  )
}
