import { useEffect, useState } from "react"
import { RefreshCw } from "lucide-react"
import { admin } from "@/api/client"
import type { Usage } from "@/api/types"
import { Button } from "@/components/ui/button"
import { reportError } from "@/lib/utils"

const dollars = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD", maximumFractionDigits: 6 })

export function UsageOverview() {
  const [usage, setUsage] = useState<Usage>()
  const [busy, setBusy] = useState(false)
  function refresh() {
    setBusy(true)
    admin.usage().then(setUsage).catch(reportError).finally(() => setBusy(false))
  }
  useEffect(refresh, [])

  return (
    <section className="space-y-4 text-sm">
      <div className="flex items-center justify-between">
        <h3 className="font-medium">Token usage and cost</h3>
        <Button size="icon-sm" variant="outline" aria-label="Refresh usage" disabled={busy} onClick={refresh}><RefreshCw /></Button>
      </div>
      {usage && (
        <div className="overflow-auto">
          <table className="w-full text-right whitespace-nowrap tabular-nums">
            <thead className="text-muted-foreground">
              <tr className="border-b [&>th]:p-2 [&>th]:font-normal">
                <th className="text-left">Engine</th><th>Input</th><th>Output</th><th>Cost</th>
              </tr>
            </thead>
            <tbody>
              {(usage.attempts ?? []).map(row => (
                <tr key={row.id} className="border-b [&>td]:p-2">
                  <td className="text-left">{row.engine} <span className="text-xs text-muted-foreground">{row.status}</span></td>
                  <td>{row.input_tokens.toLocaleString()}</td><td>{row.output_tokens.toLocaleString()}</td>
                  <td>{dollars.format(row.cost_micros / 1e6)}</td>
                </tr>
              ))}
            </tbody>
            <tfoot className="font-medium">
              <tr className="[&>td]:p-2">
                <td className="text-left">Total</td><td>{usage.input_tokens.toLocaleString()}</td>
                <td>{usage.output_tokens.toLocaleString()}</td><td>{dollars.format(usage.cost_micros / 1e6)}</td>
              </tr>
            </tfoot>
          </table>
        </div>
      )}
    </section>
  )
}
