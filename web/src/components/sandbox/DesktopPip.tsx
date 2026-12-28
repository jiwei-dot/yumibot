import { useEffect, useRef, useState } from "react"
import { GripHorizontal, Maximize2, X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { VncCanvas, type StageProps } from "./VncCanvas"

interface Point { left: number; top: number }
interface Props { stage: StageProps; expand: () => void; exit: () => void }

function bounds(position?: Point) {
  const width = Math.min(320, window.innerWidth * 0.72, window.innerHeight * 16 / 9)
  const height = width * 9 / 16
  const right = window.innerWidth - width
  const bottom = window.innerHeight - height
  return {
    width, height,
    left: Math.max(0, Math.min(position?.left ?? right - 16, right)),
    top: Math.max(0, Math.min(position?.top ?? 64, bottom)),
  }
}

const arrows: Record<string, [number, number]> = {
  ArrowUp: [0, -1], ArrowDown: [0, 1], ArrowLeft: [-1, 0], ArrowRight: [1, 0],
}

export function DesktopPip({ stage, expand, exit }: Props) {
  const [position, move] = useState(() => bounds())
  const drag = useRef<{ id: number; x: number; y: number } | null>(null)
  useEffect(() => {
    const resize = () => move(prev => bounds(prev))
    window.addEventListener("resize", resize)
    return () => window.removeEventListener("resize", resize)
  }, [])

  return (
    <aside aria-label="Desktop preview" style={position}
      className="fixed z-30 overflow-hidden rounded-xl bg-card shadow-xl ring-1 ring-border">
      <VncCanvas {...stage} />
      <div className="absolute inset-x-1 top-1 flex items-center gap-1 rounded-lg bg-card/85 px-1 backdrop-blur-lg">
        <Button variant="ghost" size="icon-sm" aria-label="Move desktop preview" title="Drag or use arrow keys"
          className="flex-1 touch-none cursor-grab select-none active:cursor-grabbing"
          onKeyDown={e => {
            const delta = arrows[e.key]
            if (!delta) return
            e.preventDefault()
            const step = e.shiftKey ? 40 : 10
            move(p => bounds({ left: p.left + delta[0] * step, top: p.top + delta[1] * step }))
          }}
          onPointerDown={e => {
            if (drag.current || e.button !== 0) return
            e.currentTarget.setPointerCapture(e.pointerId)
            drag.current = { id: e.pointerId, x: e.clientX - position.left, y: e.clientY - position.top }
          }}
          onPointerMove={e => {
            const start = drag.current
            if (start?.id !== e.pointerId) return
            move(bounds({ left: e.clientX - start.x, top: e.clientY - start.y }))
          }}
          onLostPointerCapture={() => { drag.current = null }}
          onPointerCancel={() => { drag.current = null }}
          onPointerUp={() => { drag.current = null }}>
          <GripHorizontal className="text-muted-foreground" />
        </Button>
        <Button variant="ghost" size="icon-sm" aria-label="Expand desktop" onClick={expand}><Maximize2 /></Button>
        <Button variant="ghost" size="icon-sm" aria-label="Close desktop" onClick={exit}><X /></Button>
      </div>
    </aside>
  )
}
