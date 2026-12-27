import { useState } from "react"
import { RefreshCw } from "lucide-react"
import { admin } from "@/api/client"
import { Button } from "@/components/ui/button"
import { SettingsGroup, SettingsRow, SettingsSection } from "@/components/settings/SettingsLayout"
import { providerFor } from "@/components/providers/providers"
import { useSettings } from "./useSettings"

const dollars = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD", maximumFractionDigits: 6 })

export function UsageOverview() {
  const [limit, setLimit] = useState(50)
  const { data: usage, refresh, refreshing, fallback } = useSettings(admin.usage)
  if (!usage) return fallback

  const totals = [
    ["cost", "API cost", dollars.format(usage.cost_micros / 1e6)],
    ["input", "Input tokens", usage.input_tokens.toLocaleString()],
    ["output", "Output tokens", usage.output_tokens.toLocaleString()],
  ]
  const attempts = usage.attempts ?? []
  const recent = attempts.slice(-limit).reverse()

  return (
    <>
      <SettingsSection title="Workspace usage" action={
        <Button size="icon-sm" variant="ghost" aria-label="Refresh usage" disabled={refreshing}
          className="text-muted-foreground" onClick={refresh}>
          <RefreshCw className={refreshing ? "motion-safe:animate-spin" : undefined} />
        </Button>
      }>
        <SettingsGroup>
          {totals.map(([target, name, value]) => (
            <SettingsRow key={target} target={target} title={name} control={<span className="tabular-nums">{value}</span>} />
          ))}
        </SettingsGroup>
      </SettingsSection>
      <SettingsSection title="Recent attempts" target="attempts">
        <SettingsGroup className="overflow-hidden">
          {recent.length ? (
            <div className="overflow-x-auto">
              <table className="w-full text-right whitespace-nowrap tabular-nums">
                <thead className="bg-muted/30 text-xs text-muted-foreground">
                  <tr className="[&>th]:px-4 [&>th]:py-3 [&>th]:font-medium">
                    <th className="text-left">Provider</th><th>Status</th><th>Input</th><th>Output</th><th>Cost</th>
                  </tr>
                </thead>
                <tbody>
                  {recent.map(row => (
                    <tr key={row.id} className="border-t border-border/50 [&>td]:px-4 [&>td]:py-2.5">
                      <td className="text-left">{providerFor(row.engine)?.name ?? row.engine}</td>
                      <td className="text-muted-foreground">{row.status}</td>
                      <td>{row.input_tokens.toLocaleString()}</td><td>{row.output_tokens.toLocaleString()}</td>
                      <td>{dollars.format(row.cost_micros / 1e6)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : <p className="p-4 text-muted-foreground">No requests yet.</p>}
          {attempts.length > limit && <footer className="flex justify-center p-2">
            <Button variant="ghost" onClick={() => setLimit(limit + 50)}>Show 50 more</Button>
          </footer>}
        </SettingsGroup>
      </SettingsSection>
    </>
  )
}
