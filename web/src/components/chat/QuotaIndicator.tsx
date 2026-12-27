import { useEffect, useState } from "react"
import { api } from "@/api/client"
import type { QuotaSnapshot } from "@/api/types"
import { Button } from "@/components/ui/button"
import { usd, windowLabels } from "@/lib/usage"

interface Props {
  running: boolean
  openUsage: (trigger: HTMLElement) => void
}

export function QuotaIndicator({ running, openUsage }: Props) {
  const [snapshot, setSnapshot] = useState<QuotaSnapshot>()
  useEffect(() => {
    let live = true
    let timer: number
    async function refresh() {
      const data = await api.myUsage().catch(() => undefined)
      if (!live) return
      setSnapshot(data)
      timer = window.setTimeout(refresh, 60_000)
    }
    void refresh()
    return () => { live = false; window.clearTimeout(timer) }
  }, [running])

  if (!snapshot) return null
  const paused = snapshot.status === "disabled"
  // A disabled cash allowance doesn't prevent use of a subscription.
  const tightest = snapshot.windows?.filter(item => !item.unlimited && item.limit_micros !== -1
    && !(item.kind === "daily_api" && item.limit_micros === 0))
    .sort((a, b) => a.remaining_micros - b.remaining_micros)[0]
  let caption = "Paused"
  if (!paused) {
    if (!tightest) return null
    const label = windowLabels[tightest.kind] ?? "Budget"
    const left = tightest.remaining_micros
    caption = label + ": " + (left <= 0 ? "Limit reached" : usd(left) + " left")
  }
  const warning = paused || (tightest && tightest.remaining_micros <= 0)
  return (
    <Button type="button" size="xs" variant="ghost" title="Usage & limits"
      className={`rounded-full tabular-nums ${warning ? "text-destructive" : "text-muted-foreground"}`}
      onClick={event => openUsage(event.currentTarget)}>
      {caption}
    </Button>
  )
}
