import type { LiveAnnotation } from "@/api/liveTypes"
import { SkydiveCanvas } from "@/components/ui/skydive-canvas"
import { useCanvasBounds } from "./useCanvasBounds"

type Props = { canvas: HTMLCanvasElement | null; items: LiveAnnotation[]; dismiss: () => void }

export function DesktopAnnotations({ canvas, items, dismiss }: Props) {
  const bounds = useCanvasBounds(canvas)
  const { width, height } = bounds.style
  return (
    <div {...bounds} data-slot="desktop-annotations" className="pointer-events-none absolute">
      {width > 0 && height > 0 && <SkydiveCanvas width={width} height={height} items={items} dismiss={dismiss} />}
    </div>
  )
}
