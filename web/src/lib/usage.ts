import type { QuotaPreset } from "@/api/types"

const dollars = new Intl.NumberFormat("en-US", { style: "currency", currency: "USD", maximumFractionDigits: 6 })

export function usd(micros: number) {
  return dollars.format(micros / 1e6)
}

export function limit(value: number | null | undefined, currency = true) {
  if (value == null) return "Unset"
  if (value === -1) return "Unlimited"
  if (value === 0) return currency ? "Blocked ($0)" : "Blocked"
  return currency ? usd(value) : value.toLocaleString()
}

export const presetLabels: Record<QuotaPreset, string> = {
  invited: "Invited", trusted: "Trusted", admin: "Admin", custom: "Custom",
}

export const windowLabels: Record<string, string> = {
  rolling_5h: "5h", rolling_7d: "7d", rolling_30d: "30d", daily_api: "Daily API", root_budget: "Per task",
}

export function localTime(iso?: string) {
  if (!iso || iso.startsWith("0001-") || !Number.isFinite(Date.parse(iso))) return
  return new Date(iso).toLocaleString()
}
