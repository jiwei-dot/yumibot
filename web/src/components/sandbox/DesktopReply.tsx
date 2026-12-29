import type { RefObject } from "react"
import type { LiveServerEvent } from "@/api/liveTypes"
import { SkydiveReply } from "@/components/ui/skydive-reply"
import { useCanvasBounds } from "./useCanvasBounds"

interface Props {
  canvas: HTMLCanvasElement | null
  reply: LiveServerEvent
  dismiss: () => void
  capsule: RefObject<HTMLDivElement | null>
}

export function DesktopReply({ canvas, reply, dismiss, capsule }: Props) {
  const bounds = useCanvasBounds(canvas)
  return (
    <div {...bounds} data-slot="desktop-reply" className="pointer-events-none absolute">
      <SkydiveReply key={reply.reply_id ?? reply.text} title={reply.title} text={reply.text ?? ""}
        anchor={reply.anchor} capsule={capsule} dismiss={dismiss} />
    </div>
  )
}
