import { useState } from "react"
import { RefreshCw } from "lucide-react"
import { admin } from "@/api/client"
import { Button } from "@/components/ui/button"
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
    <section className="space-y-5">
      <header className="flex items-center justify-between">
        <h3 className="text-base font-semibold tracking-tight">Consumption</h3>
        <Button size="icon-sm" variant="outline" aria-label="Refresh usage" onClick={refresh}><RefreshCw /></Button>
      </header>
      <dl className="grid gap-3 sm:grid-cols-3">
        {totals.map(([name, value]) => (
          <div key={name} className="flex items-center justify-between rounded-xl border p-4 shadow-xs sm:block">
            <dt className="text-muted-foreground">{name}</dt>
            <dd className="text-lg font-semibold tracking-tight tabular-nums wrap-anywhere">{value}</dd>
          </div>
        ))}
      </dl>
      <h3 className="font-medium">Recent attempts</h3>
      {recent.length ? (
        <div className="overflow-auto rounded-xl border">
          <table className="w-full text-right whitespace-nowrap tabular-nums">
            <thead className="bg-muted text-muted-foreground">
              <tr className="[&>th]:p-3 [&>th]:font-normal">
                <th className="text-left">Engine</th><th>Status</th><th>Input</th><th>Output</th><th>Cost</th>
              </tr>
            </thead>
            <tbody>
              {recent.map(row => (
                <tr key={row.id} className="border-t [&>td]:p-3">
                  <td className="text-left">{row.engine}</td>
                  <td className="text-muted-foreground">{row.status}</td>
                  <td>{row.input_tokens.toLocaleString()}</td><td>{row.output_tokens.toLocaleString()}</td>
                  <td>{dollars.format(row.cost_micros / 1e6)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      ) : <p className="rounded-xl border border-dashed p-4 text-muted-foreground">No requests yet.</p>}
      {attempts.length > limit && (
        <Button size="sm" variant="outline" onClick={() => setLimit(limit + 50)}>Show older attempts</Button>
      )}
    </section>
  )
}
