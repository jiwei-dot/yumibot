import { useLayoutEffect, useRef, useState } from "react"
import type { LiveServerEvent } from "@/api/liveTypes"
import { cn } from "@/lib/utils"

type Props = { hud: LiveServerEvent; canvas: HTMLCanvasElement | null }
const percent = (value: number) => value / 10 + "%"

export function DesktopHud({ hud, canvas }: Props) {
  const overlay = useRef<HTMLDivElement>(null)
  const [pulse, setPulse] = useState(0)

  // noVNC letterboxes the scaled canvas when the desktop and dialog aspect ratios differ.
  useLayoutEffect(() => {
    const layer = overlay.current!
    const stage = layer.parentElement!
    if (!canvas) return
    function align() {
      const screen = canvas!.getBoundingClientRect()
      const bounds = stage.getBoundingClientRect()
      Object.assign(layer.style, {
        left: screen.left - bounds.left + "px", top: screen.top - bounds.top + "px",
        width: screen.width + "px", height: screen.height + "px",
      })
    }
    const observer = new ResizeObserver(align)
    observer.observe(canvas)
    observer.observe(stage)
    align()
    return () => observer.disconnect()
  }, [canvas])

  // Restart only the transient effects. The pointer keeps its position between events.
  useLayoutEffect(() => {
    setPulse(value => value + 1)
    const layer = overlay.current!
    layer.style.opacity = "1"
    const timer = window.setTimeout(() => { layer.style.opacity = "0" }, 1550)
    return () => window.clearTimeout(timer)
  }, [hud])

  const { x = 0, y = 0, box, kind, label } = hud
  const point = { left: percent(x), top: percent(y) }
  const click = kind === "click" || kind === "double_click" || kind === "right_click"
  return (
    <div ref={overlay} data-slot="desktop-hud" aria-hidden="true"
      className="pointer-events-none absolute inset-0 motion-safe:transition-opacity motion-safe:duration-200">
      {box && <div data-slot="hud-box" className="absolute rounded-lg border-2 border-primary/80 bg-primary/10" style={{
        left: percent(box[0]), top: percent(box[1]), width: percent(box[2] - box[0]), height: percent(box[3] - box[1]),
      }} />}
      {click && <div key={pulse} data-slot="hud-ripple" style={point}
        className="absolute size-7 -translate-1/2 rounded-full border-2 border-primary/80 bg-primary/20 motion-safe:animate-ping motion-safe:[animation-iteration-count:1] motion-safe:[animation-fill-mode:forwards]" />}
      <div data-slot="hud-cursor" style={point}
        className="absolute motion-safe:transition-[left,top] motion-safe:duration-300 ease-out">
        <svg width="22" height="26" viewBox="0 0 22 26" className="absolute -top-px -left-px fill-primary stroke-primary-foreground drop-shadow-md">
          <path d="M1 1 20 14 11 15 6 24Z" strokeWidth="1.6" strokeLinejoin="round" />
        </svg>
        {label && <span className={cn(
          "absolute max-w-[40vw] truncate rounded-full bg-primary px-2.5 py-1 text-xs font-medium text-primary-foreground shadow-md",
          x > 600 ? "right-2" : "left-4", y > 900 ? "bottom-1" : "top-4",
        )}>{label}</span>}
      </div>
    </div>
  )
}
