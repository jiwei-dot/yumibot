import { useRef, useState, type PointerEvent } from "react"
import { Button } from "@/components/ui/button"
import { reportError } from "@/lib/utils"
import { crop, snipFile, type Point } from "./snipCrop"

interface Props {
  getCanvas: () => HTMLCanvasElement | null
  cancel: () => void
  deliver: (capture: Promise<File>) => Promise<void>
}

function point(event: PointerEvent): Point {
  return { x: event.clientX, y: event.clientY }
}

export function RegionSnip({ getCanvas, cancel, deliver }: Props) {
  const drag = useRef<{ start: Point; id: number } | null>(null)
  const [box, setBox] = useState<{ left: number; top: number; width: number; height: number; label: string }>()
  const [invalid, setInvalid] = useState(false)

  function select(e: PointerEvent<HTMLDivElement>, finish: boolean) {
    const current = drag.current
    if (!current || current.id !== e.pointerId) return
    const canvas = getCanvas()
    const region = canvas && crop(canvas, current.start, point(e))
    if (finish) drag.current = null
    if (!canvas || !region) {
      setBox(undefined)
      if (finish) setInvalid(true)
      return
    }
    if (finish) {
      void deliver(snipFile(canvas, region)).catch(reportError)
      cancel()
      return
    }
    const rect = canvas.getBoundingClientRect()
    const overlay = e.currentTarget.getBoundingClientRect()
    setBox({
      left: rect.left - overlay.left + region.x * rect.width / canvas.width,
      top: rect.top - overlay.top + region.y * rect.height / canvas.height,
      width: region.width * rect.width / canvas.width,
      height: region.height * rect.height / canvas.height,
      label: `${region.width} × ${region.height} px`,
    })
  }

  return (
    <div aria-label="Select desktop region" className="absolute inset-0 cursor-crosshair touch-none overflow-hidden select-none"
      onPointerDown={e => {
        if (e.button !== 0 || drag.current) return
        e.currentTarget.setPointerCapture(e.pointerId)
        drag.current = { start: point(e), id: e.pointerId }
        setInvalid(false)
      }}
      onPointerMove={e => select(e, false)} onPointerUp={e => select(e, true)}
      onPointerCancel={cancel} onLostPointerCapture={() => { if (drag.current) cancel() }}>
      {box ? <div className="pointer-events-none absolute border-2 border-primary shadow-[0_0_0_200vmax] shadow-foreground/50"
        style={{ top: box.top, left: box.left, width: box.width, height: box.height }} /> :
        <div className="pointer-events-none absolute inset-0 bg-background/40" />}
      <div className="absolute top-3 left-1/2 flex -translate-x-1/2 items-center gap-2 rounded-xl bg-card/95 py-1 pr-1 pl-3 text-xs whitespace-nowrap shadow-lg">
        <span role="status">{box?.label ?? (invalid ? "Select part of the desktop" : "Drag to capture")}</span>
        <Button autoFocus variant="ghost" size="sm" onPointerDown={e => e.stopPropagation()} onClick={cancel}>Cancel</Button>
      </div>
    </div>
  )
}
