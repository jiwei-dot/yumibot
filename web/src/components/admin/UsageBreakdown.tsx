import type { ReactNode } from "react"
import type { AttemptSummary, UsageBucket, UsageSummary } from "@/api/types"
import { providerFor } from "@/components/providers/providers"
import { SettingsGroup, SettingsSection } from "@/components/settings/SettingsLayout"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { localTime, usd } from "@/lib/usage"

const groups = [["by_user", "User"], ["by_engine", "Engine"], ["by_model", "Model"]] as const
const common = ["API cash", "Equiv. cost", "Reserved", "Input", "Cached", "Output", "Reasoning"]

function Metrics({ row }: { row: AttemptSummary | UsageBucket }) {
  return <>
    <td>{usd("cost_micros" in row ? row.cost_micros : row.api_cost_micros)}</td>
    <td>{usd(row.equivalent_cost_micros ?? 0)}</td><td>{usd(row.reserved_micros ?? 0)}</td>
    <td>{row.input_tokens.toLocaleString()}</td><td>{(row.cached_input_tokens ?? 0).toLocaleString()}</td>
    <td>{row.output_tokens.toLocaleString()}</td><td>{(row.reasoning_tokens ?? 0).toLocaleString()}</td>
  </>
}

function UsageTable({ columns, children }: { columns: string[]; children: ReactNode[] }) {
  if (!children.length) return <p className="p-4 text-muted-foreground">No requests yet.</p>
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-right text-xs whitespace-nowrap tabular-nums">
        <thead className="bg-muted/30 text-muted-foreground">
          <tr className="[&>th]:px-3 [&>th]:py-3 [&>th]:font-medium [&>th:first-child]:text-left">
            {[...columns, ...common].map(column => <th scope="col" key={column}>{column}</th>)}
          </tr>
        </thead>
        <tbody className="divide-y divide-border/50 [&_td]:px-3 [&_td]:py-2.5 [&_td:first-child]:text-left">
          {children}
        </tbody>
      </table>
    </div>
  )
}

export function UsageBreakdown({ usage }: { usage: UsageSummary }) {
  return (
    <SettingsSection title="Usage breakdown">
      <Tabs defaultValue="by_user">
        <TabsList aria-label="Group usage by" className="max-w-full">
          {groups.map(([key, label]) => <TabsTrigger key={key} value={key} className="text-xs">
            By {label.toLowerCase()}
          </TabsTrigger>)}
        </TabsList>
        {groups.map(([key, label]) => <TabsContent key={key} value={key}>
          <SettingsGroup className="overflow-hidden">
            <UsageTable columns={[label, "Attempts"]}>
              {(usage[key] ?? []).map(row => <tr key={row.key}>
                <td>{row.label || row.key}</td><td>{row.attempts.toLocaleString()}</td><Metrics row={row} />
              </tr>)}
            </UsageTable>
          </SettingsGroup>
        </TabsContent>)}
      </Tabs>
    </SettingsSection>
  )
}

export function RecentAttempts({ attempts }: { attempts: AttemptSummary[] }) {
  return (
    <UsageTable columns={["Model / provider", "Status", "Auth kind", "Cost source"]}>
      {attempts.map(row => <tr key={row.id}>
        <td>
          <div className="font-medium">{row.model || providerFor(row.engine)?.name || row.engine}</div>
          <div className="text-muted-foreground">
            {[row.model && (providerFor(row.engine)?.name ?? row.engine), localTime(row.created_at)].filter(Boolean).join(" · ")}
          </div>
        </td>
        <td>{row.status}</td>
        <td>{row.auth_kind === "oauth_subscription" ? "Subscription" : row.auth_kind === "api_key" ? "API key" : "—"}</td>
        <td>{row.cost_source?.replaceAll("_", " ") || "—"}</td>
        <Metrics row={row} />
      </tr>)}
    </UsageTable>
  )
}
