import { useLayoutEffect, useRef, useState } from "react"

// noVNC centers the scaled desktop inside the stage, leaving letterboxes on either axis.
export function useCanvasBounds(canvas: HTMLCanvasElement | null) {
  const ref = useRef<HTMLDivElement>(null)
  const [style, setStyle] = useState({ left: 0, top: 0, width: 0, height: 0 })
  useLayoutEffect(() => {
    const stage = ref.current?.parentElement
    if (!stage || !canvas) return
    const align = () => {
      const screen = canvas.getBoundingClientRect()
      const bounds = stage.getBoundingClientRect()
      setStyle({ left: screen.left - bounds.left, top: screen.top - bounds.top, width: screen.width, height: screen.height })
    }
    const observer = new ResizeObserver(align)
    observer.observe(canvas)
    observer.observe(stage)
    align()
    return () => observer.disconnect()
  }, [canvas])
  return { ref, style }
}
