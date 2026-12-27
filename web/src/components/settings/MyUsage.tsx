import { RefreshCw } from "lucide-react"
import { api } from "@/api/client"
import type { QuotaSnapshot, QuotaWindowSnapshot } from "@/api/types"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { limit, localTime, presetLabels, usd, windowLabels } from "@/lib/usage"
import { SettingsGroup, SettingsRow, SettingsSection } from "./SettingsLayout"
import { useSettings } from "./useSettings"

function BudgetWindow({ window: item }: { window: QuotaWindowSnapshot }) {
  const { kind, used_micros: used, reserved_micros: reserved, limit_micros: cap, remaining_micros: left } = item
  const unlimited = item.unlimited || cap === -1
  const release = localTime(item.next_release_at)
  const label = (windowLabels[kind] ?? "Budget") + (kind.startsWith("rolling_") ? " rolling" : "")
  return (
    <div className="space-y-2 p-4 tabular-nums">
      <div className="flex flex-wrap items-center justify-between gap-1 font-medium">
        <span>{label}</span>
        {unlimited ? "Unlimited" : <span className={left <= 0 ? "text-destructive" : undefined}>
          {cap === 0 ? limit(cap) : usd(left) + " remaining"}
        </span>}
      </div>
      {!unlimited && cap > 0 &&
        <div role="progressbar" aria-label={label} aria-valuemin={0} aria-valuemax={cap}
          aria-valuenow={Math.min(cap, used + reserved)} aria-valuetext={`${usd(used)} used, ${usd(reserved)} reserved`}
          className="flex h-1.5 overflow-hidden rounded-full bg-muted">
          <div className="shrink-0 bg-primary" style={{ width: `${used / cap * 100}%` }} />
          <div className="shrink-0 bg-primary/40" style={{ width: `${reserved / cap * 100}%` }} />
        </div>}
      <div className="flex flex-wrap justify-between gap-1 text-xs text-muted-foreground">
        <span>{usd(used)} used + {usd(reserved)} reserved{!unlimited && " / " + usd(cap)}</span>
        {!unlimited && release && <span>Next release <time dateTime={item.next_release_at}>{release}</time></span>}
      </div>
    </div>
  )
}

function counter({ used, limit: cap, unlimited }: QuotaSnapshot["requests"]) {
  return `${used.toLocaleString()} / ${unlimited ? "Unlimited" : limit(cap, false)}`
}

export function MyUsage() {
  const { data, fallback, refresh, refreshing } = useSettings(api.myUsage)
  if (!data) return fallback
  const { status, preset, windows, requests, active_roots, today } = data
  const tokens = [
    ["Input", today.input_tokens], ["Cached", today.cached_input_tokens], ["Cache writes", today.cache_creation_tokens],
    ["Output", today.output_tokens], ["Reasoning", today.reasoning_tokens],
  ] as const
  return (
    <>
      <SettingsSection title="My usage & limits" target="windows"
        description={<span className="flex flex-wrap items-center gap-2">
          <Badge variant={status === "disabled" ? "destructive" : "secondary"}>{status === "disabled" ? "Paused" : "Active"}</Badge>
          {preset && <Badge variant="outline">{presetLabels[preset]}</Badge>}
          {localTime(data.as_of) && <span>As of {localTime(data.as_of)}</span>}
        </span>}
        action={<Button size="sm" variant="outline" onClick={refresh} disabled={refreshing}>
          <RefreshCw className={refreshing ? "motion-safe:animate-spin" : undefined} /> Refresh
        </Button>}>
        <SettingsGroup>
          {windows?.map(item => <BudgetWindow key={item.kind} window={item} />)}
          <SettingsRow title="Requests / min" control={counter(requests)} />
          <SettingsRow title="Active tasks" control={counter(active_roots)} />
        </SettingsGroup>
      </SettingsSection>
      <SettingsSection title="Today’s usage" target="today">
        <SettingsGroup className="tabular-nums">
          <SettingsRow title="Est. usage" description="Equivalent cost in USD" control={usd(today.equivalent_cost_micros)} />
          <dl className="grid grid-cols-[repeat(auto-fit,minmax(6rem,1fr))] gap-3 p-4">
            {tokens.map(([label, value]) => <div key={label}>
              <dt className="text-xs text-muted-foreground">{label}</dt>
              <dd className="mt-1 font-medium">{value.toLocaleString()}</dd>
            </div>)}
          </dl>
        </SettingsGroup>
      </SettingsSection>
    </>
  )
}
