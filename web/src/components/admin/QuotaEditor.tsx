import { useId, useState } from "react"
import type { QuotaPreset, UserQuota } from "@/api/types"
import { SettingsForm } from "@/components/settings/SettingsForm"
import { SettingsGroup, SettingsRow } from "@/components/settings/SettingsLayout"
import { Button } from "@/components/ui/button"
import { Switch } from "@/components/ui/switch"
import { presetLabels } from "@/lib/usage"
import { UnitInput } from "./UnitInput"

// Numeric policy values mirror contract.PresetQuota. Never change account status or model permissions here.
const presets = {
  invited: {
    rolling_5h_micros: 1e6, rolling_7d_micros: 5e6, rolling_30d_micros: 15e6, root_budget_micros: 500_000,
    daily_api_micros: 0, root_turn_api_micros: 0, requests_per_minute: 10,
    max_active_roots: 1, max_parallel_requests: 2, allow_api_fallback: false,
  },
  trusted: {
    rolling_5h_micros: 5e6, rolling_7d_micros: 25e6, rolling_30d_micros: 75e6, root_budget_micros: 2e6,
    daily_api_micros: 2e6, root_turn_api_micros: 1e6, requests_per_minute: 30,
    max_active_roots: 2, max_parallel_requests: 4, allow_api_fallback: true,
  },
  admin: {
    rolling_5h_micros: -1, rolling_7d_micros: -1, rolling_30d_micros: -1, root_budget_micros: -1,
    daily_api_micros: -1, root_turn_api_micros: -1, requests_per_minute: 120,
    max_active_roots: 4, max_parallel_requests: 8, allow_api_fallback: true,
  },
} satisfies Record<Exclude<QuotaPreset, "custom">, UserQuota>

const fields = [
  ["rolling_5h_micros", "5h rolling", "5h"],
  ["rolling_7d_micros", "7d rolling", "7d"],
  ["rolling_30d_micros", "30d rolling", "30d"],
  ["root_budget_micros", "Per task (root)", "root"],
  ["daily_api_micros", "Daily API budget", "daily"],
  ["root_turn_api_micros", "API budget per task", "task"],
  ["requests_per_minute", "Requests per minute (RPM)", "rate"],
  ["max_active_roots", "Max active tasks", "tasks"],
  ["max_parallel_requests", "Max parallel requests", "parallel"],
] as const

type Field = typeof fields[number][0]
type Draft = Partial<Record<Field, { value?: string; unlimited?: boolean }>>

function fieldValue(amount: number | null | undefined, currency: boolean) {
  if (amount == null || amount === -1) return ""
  return String(amount / (currency ? 1e6 : 1))
}

interface Props {
  quota: UserQuota
  personal?: boolean
  save: (quota: UserQuota) => Promise<void>
  inherit?: () => Promise<void>
}

export function QuotaEditor({ quota, personal, save, inherit }: Props) {
  const id = useId()
  const [preset, setPreset] = useState<keyof typeof presets>()
  const [draft, setDraft] = useState<Draft>({})
  const [fallback, setFallback] = useState<boolean>()
  const base = preset ? { ...quota, ...presets[preset], preset } : quota
  const allow = fallback ?? !!base.allow_api_fallback
  const next = { ...base }
  let custom = allow !== !!base.allow_api_fallback
  if (custom) next.allow_api_fallback = allow
  for (const [key] of fields) {
    const edit = draft[key]
    if (!edit) continue
    const currency = key.endsWith("_micros")
    const value = edit.value ?? fieldValue(base[key], currency)
    const unlimited = edit.unlimited ?? base[key] === -1
    if (!unlimited && value === "" && base[key] == null) continue
    const amount = unlimited ? -1 : Math.round(Number(value) * (currency ? 1e6 : 1))
    if (amount !== base[key] || (!unlimited && !value)) custom = true
    next[key] = amount
  }
  if (custom) next.preset = "custom"

  function reset(selection?: keyof typeof presets) {
    setPreset(selection)
    setDraft({})
    setFallback(undefined)
  }

  return (
    <SettingsForm dirty={custom || !!preset} reset={() => reset()} action={personal ? "Apply personal limits" : undefined}
      save={async () => { await save(next); reset() }} inherit={inherit && (async () => { await inherit(); reset() })}>
      <SettingsGroup variant={personal ? "flat" : undefined}>
        <SettingsRow title="Quota preset" description="Choose a starting point, then adjust individual limits."
          control={<div className="flex flex-wrap gap-1">
            {(["invited", "trusted", "admin"] as const).map(name =>
              <Button key={name} type="button" size="sm" variant={next.preset === name ? "secondary" : "outline"}
                aria-pressed={next.preset === name} onClick={() => reset(name)}>{presetLabels[name]}</Button>)}
          </div>} />
        {fields.map(([key, title, name]) => {
          const currency = key.endsWith("_micros")
          const amount = base[key]
          const value = draft[key]?.value ?? fieldValue(amount, currency)
          const unlimited = draft[key]?.unlimited ?? amount === -1
          const change = (edit: Draft[Field]) => setDraft({ ...draft, [key]: { ...draft[key], ...edit } })
          return (
            <SettingsRow key={key} title={title} target={personal ? undefined : name} htmlFor={id + key}
              control={<div className="flex flex-wrap items-center gap-3">
                <div className="w-28">
                  <UnitInput id={id + key} name={name} currency={currency && !unlimited} step={currency ? 0.000001 : 1}
                    min={0} value={unlimited ? "" : value} placeholder={unlimited ? "Unlimited" : "Unset"}
                    disabled={unlimited} required={amount != null}
                    onChange={event => change({ value: event.target.value })} />
                </div>
                <label className="flex items-center gap-2 text-xs text-muted-foreground">
                  <Switch size="sm" aria-label={title + " unlimited"} checked={unlimited}
                    onCheckedChange={checked => change({ unlimited: checked })} /> Unlimited
                </label>
              </div>} />
          )
        })}
        <SettingsRow title="Allow paid API fallback" htmlFor={id + "fallback"}
          control={<Switch id={id + "fallback"} checked={allow} onCheckedChange={setFallback} />} />
      </SettingsGroup>
    </SettingsForm>
  )
}
