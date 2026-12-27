import { useState } from "react"
import { admin } from "@/api/client"
import { Input } from "@/components/ui/input"
import { AdvancedSettings } from "@/components/settings/AdvancedSettings"
import { SettingsForm } from "@/components/settings/SettingsForm"
import { SettingsGroup, SettingsRow, SettingsSection } from "@/components/settings/SettingsLayout"
import { ProviderOrder } from "./ProviderOrder"
import { UnitInput } from "./UnitInput"
import { useSettings } from "./useSettings"

const resources = [
  ["memory", "Memory", "Maximum memory available to apps.", "GB", { min: 0.5, max: 64, step: "any" }],
  ["cpus", "CPU limit", "How much CPU time apps can use.", "CPUs", { min: 0.5, max: 32, step: "any" }],
  ["pause", "Pause when idle", "Pause apps after this much inactivity.", "min", { min: 1 }],
  ["stop", "Stop when idle", "Free memory after this total idle time. Files stay on disk.", "min", { min: 1 }],
] as const

export function RuntimeSettings() {
  const { data, setData, fallback } = useSettings(admin.runtime)
  const [draft, setDraft] = useState<Record<string, string>>({})
  const [order, setOrder] = useState<string[]>()
  if (!data) return fallback

  const original = {
    memory: data.memory_mb / 1024, cpus: data.cpus, pause: data.idle_pause_minutes,
    stop: data.idle_stop_minutes, skills: data.skills_dir,
  }
  const fields = { ...original, ...draft }
  const auto_engine_order = order ?? data.auto_engine_order
  const dirty = resources.some(([key]) => draft[key] === "" || Number(fields[key]) !== original[key])
    || fields.skills.trim() !== original.skills
    || auto_engine_order.join() !== data.auto_engine_order.join()

  function reset() {
    setDraft({})
    setOrder(undefined)
  }

  return (
    <SettingsForm dirty={dirty} reset={reset} save={async () => {
      const next = {
        memory_mb: Math.round(Number(fields.memory) * 1024), cpus: Number(fields.cpus),
        idle_pause_minutes: Number(fields.pause), idle_stop_minutes: Number(fields.stop),
        skills_dir: fields.skills.trim(), auto_engine_order,
      }
      if (next.idle_stop_minutes < next.idle_pause_minutes) throw new Error("Stop time must be at least as long as pause time.")
      await admin.saveRuntime(next)
      setData(next)
      reset()
    }}>
      <SettingsSection title="Cloud computers" description="Resource limits apply to each person’s computer.">
        <SettingsGroup>
          {resources.map(([key, title, description, unit, limits]) => (
            <SettingsRow key={key} title={title} htmlFor={key} target={key} description={description}
              control={<UnitInput id={key} name={key} unit={unit} {...limits} value={fields[key]}
                onChange={e => setDraft({ ...draft, [key]: e.target.value })} />} />
          ))}
        </SettingsGroup>
      </SettingsSection>
      <SettingsSection title="Agent defaults">
        <SettingsGroup>
          <SettingsRow title="Auto provider order" target="order" description="Auto tries these providers from top to bottom."
            control={<ProviderOrder order={auto_engine_order} change={setOrder} />} />
          <AdvancedSettings target="skills">
            <SettingsRow title="Skills folder" htmlFor="skills" target="skills"
              description="Optional folder on the host that supplies shared skills."
              control={<Input id="skills" className="w-72 max-w-full" name="skills" value={fields.skills}
                onChange={e => setDraft({ ...draft, skills: e.target.value })} placeholder="/path/to/skills" />} />
          </AdvancedSettings>
        </SettingsGroup>
      </SettingsSection>
    </SettingsForm>
  )
}
