import { useState, type FormEvent, type ReactNode } from "react"
import { toast } from "sonner"
import { admin } from "@/api/client"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"
import { reportError } from "@/lib/utils"
import { providers } from "./providers"
import { SettingRow, SettingSection } from "./SettingSection"
import { UnitInput } from "./UnitInput"
import { useSettings } from "./useSettings"

// Auto can only use engines registered by the runtime.
const autoEngines = providers.filter(p => p.engine !== "antigravity").map(p => p.engine)

function list(value: FormDataEntryValue | null) {
  return String(value ?? "").split(/[,\s]+/).filter(Boolean)
}

function SettingsForm({ action, save, children }: {
  action: string
  save: (data: FormData) => Promise<void>
  children: ReactNode
}) {
  const [busy, setBusy] = useState(false)

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const data = new FormData(event.currentTarget)
    setBusy(true)
    try {
      await save(data)
      toast.success("Settings saved")
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  return (
    <form onSubmit={submit}>
      <fieldset disabled={busy} className="grid min-w-0 gap-6">
        {children}
        <Button className="-mt-3 justify-self-end" size="sm">{action}</Button>
      </fieldset>
    </form>
  )
}

function NetworkForm() {
  const { data, fallback } = useSettings(admin.network)
  if (!data) return fallback

  return (
    <SettingsForm action="Save network" save={form => admin.saveNetwork({
      outbound_proxy: String(form.get("proxy")).trim(),
      allowed_hosts: [...new Set(list(form.get("hosts")))],
    })}>
      <SettingSection title="Provider network">
        <SettingRow title="Outbound proxy" htmlFor="proxy" description="Include a port and use an address reachable from the gateway. Leave blank to connect directly."
          control={<Input id="proxy" className="w-64 max-w-full font-mono tabular-nums" type="url" name="proxy"
            defaultValue={data.outbound_proxy} placeholder="http://proxy.example.com:3128" />} />
        <SettingRow title="Additional domains" htmlFor="hosts"
          description={data.default_hosts?.length ? <>Already allowed · <span className="font-mono tabular-nums">{data.default_hosts.join(", ")}</span></> : "Allow other provider domains."}
          control={<Textarea id="hosts" className="w-64 max-w-full font-mono tabular-nums" name="hosts"
            placeholder="One domain per line" defaultValue={data.allowed_hosts?.join("\n")} />} />
      </SettingSection>
    </SettingsForm>
  )
}

function RuntimeForm() {
  const { data, fallback } = useSettings(admin.runtime)
  if (!data) return fallback

  async function save(form: FormData) {
    const idle_pause_minutes = Number(form.get("pause"))
    const idle_stop_minutes = Number(form.get("stop"))
    const auto_engine_order = list(form.get("order"))
    if (idle_stop_minutes < idle_pause_minutes) throw new Error("Idle stop must be at least as long as idle pause.")
    if (!auto_engine_order.length || auto_engine_order.some(id => !autoEngines.some(engine => engine === id))
      || new Set(auto_engine_order).size !== auto_engine_order.length) {
      throw new Error("Enter a list of supported engines, with each engine listed only once.")
    }
    await admin.saveRuntime({
      skills_dir: String(form.get("skills")).trim(),
      memory_mb: Math.round(Number(form.get("memory")) * 1024),
      cpus: Number(form.get("cpus")),
      idle_pause_minutes, idle_stop_minutes, auto_engine_order,
    })
  }

  return (
    <SettingsForm action="Save runtime" save={save}>
      <SettingSection title="Cloud computers" description="Resource limits apply to each person’s computer.">
        <SettingRow title="Memory" htmlFor="memory" description="Maximum memory available to apps."
          control={<UnitInput id="memory" name="memory" unit="GB" min={0.5} max={64} step="any"
            defaultValue={data.memory_mb / 1024} />} />
        <SettingRow title="Processing power" htmlFor="cpus" description="How much CPU time apps can use."
          control={<UnitInput id="cpus" name="cpus" unit="CPUs" min={0.5} max={32} step="any" defaultValue={data.cpus} />} />
        <SettingRow title="Pause when idle" htmlFor="pause" description="Pause apps after this much inactivity."
          control={<UnitInput id="pause" name="pause" unit="min" min={1} defaultValue={data.idle_pause_minutes} />} />
        <SettingRow title="Stop when idle" htmlFor="stop" description="Free memory after this total idle time. Files stay on disk."
          control={<UnitInput id="stop" name="stop" unit="min" min={1} defaultValue={data.idle_stop_minutes} />} />
      </SettingSection>
      <SettingSection title="Agent defaults">
        <SettingRow title="Preferred engines" htmlFor="order"
          description={`List engines in the order Auto should try them. Choose from ${autoEngines.join(", ")}.`}
          control={<Input id="order" className="w-64 max-w-full" name="order" defaultValue={data.auto_engine_order.join(", ")}
            required spellCheck={false} />} />
        <SettingRow title="Skills folder" htmlFor="skills" description="Optional folder on the host that supplies shared skills."
          control={<Input id="skills" className="w-64 max-w-full" name="skills" defaultValue={data.skills_dir} placeholder="/path/to/skills" />} />
      </SettingSection>
    </SettingsForm>
  )
}

export function SystemSettings() {
  return (
    <div className="space-y-6">
      <RuntimeForm />
      <NetworkForm />
    </div>
  )
}
