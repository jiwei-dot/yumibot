import { useLayoutEffect, useRef, useState, type RefObject } from "react"
import { Check, Copy, X } from "lucide-react"
import { cn, reportError } from "@/lib/utils"
import { Button } from "./button"

export type Anchor = [number, number] | [number, number, number, number]
type Obstacle = RefObject<HTMLElement | null>
const charcoal = "bg-[#1C212B] text-white shadow-[0_4px_16px_rgb(0_0_0/0.16)]"
const clamp = (value: number, max: number) => Math.max(8, Math.min(value, max - 8))

// Use the rendered size, including wrapping and font changes, to flip beside the target.
function useAnchor(anchor?: Anchor, capsule?: Obstacle) {
  const ref = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const bubble = ref.current!
    const layer = bubble.parentElement!
    const bar = capsule?.current
    function place() {
      const bounds = layer.getBoundingClientRect()
      const { width, height } = bounds
      const barTop = bar?.getBoundingClientRect().top
      const bottom = barTop == null ? height : Math.min(height, barTop - bounds.top - 8)
      bubble.style.setProperty("--room", Math.max(0, bottom - 16) + "px")
      const w = bubble.offsetWidth, h = bubble.offsetHeight
      let left = (width - w) / 2, top = bottom - h - 8
      if (anchor) {
        const [x, y, right = x, base = y] = anchor
        const x1 = x * width / 1000, x2 = right * width / 1000
        const y1 = y * height / 1000, y2 = base * height / 1000
        if (x2 + w + 22 <= width || x1 >= w + 22) {
          left = x2 + w + 22 <= width ? x2 + 14 : x1 - w - 14
          top = (y1 + y2 - h) / 2
        } else {
          left = (x1 + x2 - w) / 2
          top = y2 + h + 22 <= bottom ? y2 + 14 : y1 - h - 14
        }
      }
      bubble.style.left = clamp(left, width - w) + "px"
      bubble.style.top = clamp(top, bottom - h) + "px"
    }
    const observer = new ResizeObserver(place)
    observer.observe(layer)
    observer.observe(bubble)
    if (bar) observer.observe(bar)
    window.addEventListener("resize", place)
    place()
    return () => {
      observer.disconnect()
      window.removeEventListener("resize", place)
    }
  }, [anchor, capsule])
  return ref
}

export function SkydiveCallout({ anchor, text }: { anchor: Anchor; text: string }) {
  const ref = useAnchor(anchor)
  return (
    <div ref={ref} className={cn(charcoal,
      "pointer-events-none absolute w-max max-w-[calc(100%-1rem)] max-h-[var(--room)] overflow-hidden rounded-full px-3.5 py-2 text-base leading-snug wrap-anywhere")}>
      {text}
    </div>
  )
}

interface Props {
  text: string
  title?: string
  anchor?: Anchor
  capsule: Obstacle
  dismiss: () => void
}

export function SkydiveReply({ text, title, anchor, capsule, dismiss }: Props) {
  const ref = useAnchor(anchor, capsule)
  const [copied, setCopied] = useState(false)
  const short = !title && !/[\r\n]/.test(text) && [...text].length <= 28
  async function copy() {
    try {
      await window.navigator.clipboard.writeText([title, text].filter(Boolean).join("\n"))
      setCopied(true)
    } catch {
      reportError(new Error("Couldn’t copy the reply."))
    }
  }

  return (
    <div ref={ref} role="region" aria-label="Desktop reply" style={{ maxWidth: "calc(100% - 1rem)" }}
      className={cn(charcoal, "group pointer-events-auto absolute w-max text-[17px] leading-relaxed select-text",
        short ? "rounded-full" : "rounded-2xl")}>
      <div className={cn("overflow-y-auto overscroll-contain whitespace-pre-wrap wrap-anywhere",
        short ? "max-h-[var(--room)] px-4 py-2 leading-6" : "max-h-[min(38dvh,var(--room))] max-w-sm px-4 py-3")}>
        {!short && <div className="float-right -mt-1 -mr-2 ml-2 flex text-white/70">
          <Button variant="ghost" size="icon-xs" className="rounded-full hover:bg-white/15 hover:text-white"
            aria-label={copied ? "Copied" : "Copy reply"} onClick={copy}>
            {copied ? <Check /> : <Copy />}
          </Button>
          <Button variant="ghost" size="icon-xs" className="rounded-full hover:bg-white/15 hover:text-white"
            aria-label="Dismiss reply" onClick={dismiss}><X /></Button>
        </div>}
        {title && <div className="mb-1 font-medium">{title}</div>}
        {text}
      </div>
      {short && <Button variant="ghost" size="icon-xs" aria-label="Dismiss reply" onClick={dismiss}
        className="absolute -top-2 -right-1 rounded-full bg-white text-black opacity-0 shadow-md transition-opacity group-focus-within:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100">
        <X />
      </Button>}
    </div>
  )
}
