import { useEffect, useRef, useState } from "react"
import { Check, Copy } from "lucide-react"
import { Button } from "@/components/ui/button"
import { reportError } from "@/lib/utils"
import { CrossCheckMenu, type CrossCheckProps } from "./CrossCheckMenu"

interface Props extends CrossCheckProps {
  answer: string
  timestamp?: string
  engine?: string
  model?: string
}

export function MessageActions({ answer, timestamp, engine, model, ...review }: Props) {
  const [copied, setCopied] = useState(false)
  const timer = useRef<number>(undefined)
  useEffect(() => () => window.clearTimeout(timer.current), [])
  const date = timestamp ? new Date(timestamp) : undefined
  const Icon = copied ? Check : Copy
  async function copy() {
    try {
      await navigator.clipboard.writeText(answer)
      setCopied(true)
      window.clearTimeout(timer.current)
      timer.current = window.setTimeout(() => setCopied(false), 1500)
    } catch {
      reportError(new Error("Couldn’t copy the answer."))
    }
  }

  return (
    <footer className="-ml-1 flex items-center gap-2 text-xs text-muted-foreground opacity-0 transition-opacity group-focus-within:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100 [@media(pointer:coarse)]:opacity-100">
      {answer && <Button variant="ghost" size="icon-xs" aria-label={copied ? "Copied" : "Copy"} onClick={copy}>
        <Icon className="size-3.5" />
      </Button>}
      <CrossCheckMenu {...review} />
      {date && Number.isFinite(date.getTime()) && (
        <time dateTime={timestamp} title={date.toLocaleString()} className="shrink-0 tabular-nums">
          {date.toLocaleTimeString(undefined, { hour: "2-digit", minute: "2-digit" })}
        </time>
      )}
      {engine && <span className="truncate">{[engine, model].filter(Boolean).join(" · ")}</span>}
    </footer>
  )
}
