import { useCallback, useState } from "react"
import { RefreshCw } from "lucide-react"
import { admin } from "@/api/client"
import type { UsageSummary } from "@/api/types"
import { SettingsGroup, SettingsRow, SettingsSection } from "@/components/settings/SettingsLayout"
import { useSettings } from "@/components/settings/useSettings"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { usd } from "@/lib/usage"
import { reportError } from "@/lib/utils"
import { UsageBreakdown, RecentAttempts } from "./UsageBreakdown"

const ranges = [["24h", 1], ["7d", 7], ["30d", 30], ["All", 0]] as const

function Totals({ usage }: { usage: UsageSummary }) {
  const costs = [
    ["API cash cost", usage.cost_micros],
    ["Subscription equiv. cost", usage.equivalent_cost_micros],
    ["In-flight reserved", usage.reserved_micros],
  ] as const
  const tokens = [
    ["input", "Input", usage.input_tokens], ["cached", "Cached", usage.cached_input_tokens],
    ["output", "Output", usage.output_tokens], ["reasoning", "Reasoning", usage.reasoning_tokens],
  ] as const
  return (
    <div className="space-y-3 tabular-nums">
      <div className="grid gap-3 sm:grid-cols-3">
        {costs.map(([title, value], index) => <SettingsGroup key={title}>
          <SettingsRow target={index === 0 ? "cost" : undefined}
            title={<span className="text-xs text-muted-foreground">{title}</span>}
            control={<span className="text-lg font-semibold">{usd(value ?? 0)}</span>} />
        </SettingsGroup>)}
      </div>
      <SettingsGroup className="grid grid-cols-2 divide-y-0 sm:grid-cols-4">
        {tokens.map(([target, title, value]) => <SettingsRow key={target} target={target} title={title + " tokens"}
          control={(value ?? 0).toLocaleString()} />)}
      </SettingsGroup>
      {!!(usage.unpriced_attempts || usage.unmetered_attempts) &&
        <Badge variant="outline" className="text-destructive">
          {usage.unpriced_attempts ?? 0} unpriced · {usage.unmetered_attempts ?? 0} unmetered attempts
        </Badge>}
    </div>
  )
}

function RangeUsage({ days }: { days: number }) {
  const load = useCallback(async () => {
    const from = days ? new Date(Date.now() - days * 86_400_000).toISOString() : undefined
    return { from, usage: await admin.usage({ from, limit: 50 }) }
  }, [days])
  const { data, setData, refresh, refreshing, fallback } = useSettings(load)
  const [paging, setPaging] = useState(false)
  if (!data) return fallback
  const { usage, from } = data

  async function loadMore() {
    setPaging(true)
    try {
      const page = await admin.usage({ from, limit: 50, cursor: usage.next_cursor })
      setData({ from, usage: {
        ...usage, attempts: [...(usage.attempts ?? []), ...(page.attempts ?? [])], next_cursor: page.next_cursor,
      } })
    } catch (error) {
      reportError(error)
    } finally {
      setPaging(false)
    }
  }

  return (
    <div className="space-y-8">
      <SettingsSection title="Workspace usage" action={
        <Button size="icon-sm" variant="ghost" aria-label="Refresh usage" disabled={refreshing || paging}
          className="text-muted-foreground" onClick={refresh}>
          <RefreshCw className={refreshing ? "motion-safe:animate-spin" : undefined} />
        </Button>
      }>
        <Totals usage={usage} />
      </SettingsSection>
      <UsageBreakdown usage={usage} />
      <SettingsSection title="Recent attempts" target="attempts">
        <SettingsGroup className="overflow-hidden">
          <RecentAttempts attempts={usage.attempts ?? []} />
          {usage.next_cursor && <footer className="flex justify-center p-2">
            <Button variant="ghost" disabled={paging || refreshing} onClick={loadMore}>
              {paging ? "Loading…" : "Load more"}
            </Button>
          </footer>}
        </SettingsGroup>
      </SettingsSection>
    </div>
  )
}

export function UsageOverview() {
  return (
    <Tabs defaultValue="24h" className="gap-4">
      <TabsList aria-label="Time range">
        {ranges.map(([label]) => <TabsTrigger key={label} value={label}>{label}</TabsTrigger>)}
      </TabsList>
      {ranges.map(([label, days]) => <TabsContent className="min-w-0" key={label} value={label}>
        <RangeUsage days={days} />
      </TabsContent>)}
    </Tabs>
  )
}
