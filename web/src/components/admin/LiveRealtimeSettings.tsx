import { useState } from "react"
import { admin } from "@/api/client"
import type { RealtimeConfig, RealtimeTestResult } from "@/api/types"
import { AdvancedSettings } from "@/components/settings/AdvancedSettings"
import { SettingsForm } from "@/components/settings/SettingsForm"
import { SettingsGroup, SettingsRow, SettingsSection } from "@/components/settings/SettingsLayout"
import { useSettings } from "@/components/settings/useSettings"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import { UnitInput } from "./UnitInput"

const limits = [
  ["idle_timeout_seconds", "Idle auto-sleep", "seconds", { min: 15, max: 600 }],
  ["image_min_interval_ms", "Minimum screenshot interval", "ms", { min: 500, max: 30000 }],
  ["daily_budget_micros", "Daily budget cap", "USD", { min: -1, step: 0.000001 }],
  ["vad_threshold", "Server VAD threshold", "", { min: 0.1, max: 0.95, step: "any" }],
  ["silence_duration_ms", "Silence before responding", "ms", { min: 200, max: 3000 }],
] as const

export function LiveRealtimeSettings() {
  const { data, setData, fallback } = useSettings(admin.realtime)
  const [draft, setDraft] = useState<Partial<RealtimeConfig>>({})
  const [numbers, setNumbers] = useState<Record<string, string>>({})
  const [key, setKey] = useState<string>()
  const [testing, setTesting] = useState(false)
  const [result, setResult] = useState<RealtimeTestResult>()
  if (!data) return fallback

  const { api_key_configured, api_key_hint, ...saved } = data
  const next = { ...saved, ...draft }
  const values = { ...saved, daily_budget_micros: saved.daily_budget_micros < 0 ? -1 : saved.daily_budget_micros / 1e6 }
  for (const [field] of limits) {
    const n = Number(numbers[field] ?? values[field])
    next[field] = field === "daily_budget_micros" && n !== -1 ? Math.round(n * 1e6) : n
  }
  const dirty = key !== undefined || Object.values(numbers).includes("") ||
    (Object.keys(saved) as (keyof RealtimeConfig)[]).some(field => next[field] !== saved[field])

  function reset() {
    setDraft({})
    setNumbers({})
    setKey(undefined)
    setResult(undefined)
  }

  async function probe() {
    setTesting(true)
    setResult(undefined)
    try {
      setResult(await admin.testRealtime())
    } catch {
      setResult({ ok: false, latency_ms: 0, error: "Couldn’t reach the gateway. Try again." })
    } finally {
      setTesting(false)
    }
  }

  function toggle(field: "enabled" | "allow_invited") {
    return <Switch id={field} checked={next[field]} onCheckedChange={value => setDraft({ ...draft, [field]: value })} />
  }

  const hint = api_key_hint ? `Configured (${api_key_hint})` : "Configured"
  return (
    <SettingsForm dirty={dirty} reset={reset} save={async () => {
      if (key && !key.trim()) throw new Error("Use Clear key to remove the saved key.")
      const budget = Number(numbers.daily_budget_micros ?? values.daily_budget_micros)
      if (budget < 0 && budget !== -1) throw new Error("Enter a nonnegative budget or -1 for unlimited.")
      setData(await admin.saveRealtime(key === undefined ? next : { ...next, api_key: key }))
      reset()
    }}>
      <SettingsSection title="Realtime voice model">
        <SettingsGroup>
          <SettingsRow title="Enable realtime multimodal Live" target="enabled" htmlFor="enabled" control={toggle("enabled")} />
          <SettingsRow title="Provider" target="provider" htmlFor="provider" control={
            <Select value={next.provider} onValueChange={provider => setDraft({ ...draft, provider })}>
              <SelectTrigger id="provider"><SelectValue /></SelectTrigger>
              <SelectContent><SelectItem value="qwen-omni-realtime">Qwen Omni Realtime</SelectItem></SelectContent>
            </Select>} />
          <SettingsRow title="Model" htmlFor="model" target="model" control={
            <Input required id="model" className="w-72 max-w-full" value={next.model}
              onChange={e => setDraft({ ...draft, model: e.target.value })} />} />
          <SettingsRow title="WebSocket endpoint" htmlFor="endpoint" target="endpoint"
            description="Use DashScope or your Beijing or Singapore workspace URL starting with wss://."
            control={<Input required id="endpoint" type="url" pattern="wss://.+" className="w-72 max-w-full"
              value={next.endpoint_url} onChange={e => setDraft({ ...draft, endpoint_url: e.target.value })} />} />
          <SettingsRow title="API key" htmlFor="realtime-key" target="key"
            description={key === "" ? "Applying changes will remove the saved key." : "Leave blank to keep the saved key."}
            control={<div className="flex w-72 max-w-full items-center gap-2">
              <Input id="realtime-key" type="password" autoComplete="new-password"
                placeholder={api_key_configured && key !== "" ? hint : "Enter API key"}
                value={key ?? ""} onChange={e => setKey(e.target.value || undefined)} />
              {api_key_configured && <Button type="button" variant="ghost" size="sm"
                onClick={() => setKey(key === "" ? undefined : "")}>{key === "" ? "Undo" : "Clear key"}</Button>}
            </div>} />
          <SettingsRow title="Voice" htmlFor="voice" target="voice" control={
            <Select value={next.voice} onValueChange={voice => setDraft({ ...draft, voice })}>
              <SelectTrigger id="voice"><SelectValue /></SelectTrigger>
              <SelectContent>{["Tina", "Cindy", "Raymond", "Zane", "Katerina"].map(voice =>
                <SelectItem key={voice} value={voice}>{voice}</SelectItem>)}</SelectContent>
            </Select>} />
          <SettingsRow title="Allow invited users" target="invited" htmlFor="allow_invited" control={toggle("allow_invited")} />
          <SettingsRow title="Gateway connection" target="test" description={
            <span role="status" aria-live="polite">
              {dirty ? "Apply changes before testing." : !api_key_configured ? "Save an API key to test the connection."
                : result?.ok ? `Connected in ${result.latency_ms} ms` : result?.error || "Test the saved settings."}
            </span>} control={
            <Button variant="outline" type="button" disabled={testing || dirty || !api_key_configured}
              onClick={probe}>{testing ? "Testing…" : "Test connection"}</Button>} />
        </SettingsGroup>
      </SettingsSection>
      <SettingsGroup>
        <AdvancedSettings title="Cost & silence guardrails" target="guardrails" focusTrigger keepMounted>
          <SettingsGroup variant="flat">
            {limits.map(([field, title, unit, range]) =>
              <SettingsRow key={field} title={title} htmlFor={field}
                description={field === "daily_budget_micros" ? "Use 0 to pause sessions or -1 for unlimited. Positive limits are saved but not yet enforced." : undefined}
                control={<UnitInput id={field} unit={unit} {...range} value={numbers[field] ?? values[field]}
                  onChange={e => setNumbers({ ...numbers, [field]: e.target.value })} />} />)}
          </SettingsGroup>
        </AdvancedSettings>
      </SettingsGroup>
    </SettingsForm>
  )
}
