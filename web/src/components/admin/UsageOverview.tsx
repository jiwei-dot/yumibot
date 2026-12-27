import { useState } from "react"
import { RefreshCw } from "lucide-react"
import { admin } from "@/api/client"
import { Button } from "@/components/ui/button"
import { SettingRow, SettingSection } from "./SettingSection"
import { useSettings } from "./useSettings"

const dollars = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD", maximumFractionDigits: 6 })

export function UsageOverview() {
  const [limit, setLimit] = useState(50)
  const { data: usage, refresh, fallback } = useSettings(admin.usage)
  if (!usage) return fallback

  const totals = [
    ["API cost", dollars.format(usage.cost_micros / 1e6)],
    ["Input tokens", usage.input_tokens.toLocaleString()],
    ["Output tokens", usage.output_tokens.toLocaleString()],
  ]
  const attempts = usage.attempts ?? []
  const recent = attempts.slice(-limit).reverse()

  return (
    <section className="space-y-6">
      <SettingSection title={<span className="flex items-center justify-between">
        Totals
        <Button size="icon-sm" variant="outline" aria-label="Refresh usage" onClick={refresh}><RefreshCw /></Button>
      </span>}>
        {totals.map(([name, value]) => (
          <SettingRow key={name} title={name} control={<span className="font-mono font-medium tabular-nums">{value}</span>} />
        ))}
      </SettingSection>
      <SettingSection title="Recent attempts">
        {recent.length ? (
          <div className="overflow-auto">
            <table className="w-full text-right whitespace-nowrap">
              <thead className="bg-muted text-muted-foreground">
                <tr className="[&>th]:p-3 [&>th]:font-normal">
                  <th className="text-left">Engine</th><th>Status</th><th>Input</th><th>Output</th><th>Cost</th>
                </tr>
              </thead>
              <tbody>
                {recent.map(row => (
                  <tr key={row.id} className="border-t [&>td]:px-3 [&>td]:py-2.5 [&>td:nth-child(n+3)]:font-mono [&>td:nth-child(n+3)]:tabular-nums">
                    <td className="text-left">{row.engine}</td>
                    <td className="text-muted-foreground">{row.status}</td>
                    <td>{row.input_tokens.toLocaleString()}</td><td>{row.output_tokens.toLocaleString()}</td>
                    <td>{dollars.format(row.cost_micros / 1e6)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : <p className="p-4 text-muted-foreground">No requests yet.</p>}
      </SettingSection>
      {attempts.length > limit && (
        <Button size="sm" variant="outline" onClick={() => setLimit(limit + 50)}>Show older attempts</Button>
      )}
    </section>
  )
}
