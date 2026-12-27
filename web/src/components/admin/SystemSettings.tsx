import { useState, type FormEvent, type ReactNode } from "react"
import { Globe, Server } from "lucide-react"
import { toast } from "sonner"
import { admin } from "@/api/client"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"
import { reportError } from "@/lib/utils"
import { providers } from "./providers"
import { useSettings } from "./useSettings"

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
      <fieldset disabled={busy} className="grid min-w-0 gap-4 [&_label]:grid [&_label]:gap-1.5">
        {children}
        <Button className="w-fit" size="sm">{action}</Button>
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
      <label>Outbound HTTP Proxy
        <Input type="url" name="proxy" defaultValue={data.outbound_proxy} placeholder="Leave blank for a direct connection" />
      </label>
      <label>Extra Allowed Upstream Domains
        <Textarea name="hosts" placeholder="One domain per line" defaultValue={data.allowed_hosts?.join("\n")} />
        <span className="text-xs text-muted-foreground wrap-anywhere">Built in · {data.default_hosts?.join(", ")}</span>
      </label>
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
    if (!auto_engine_order.length || auto_engine_order.some(id => !providers.some(p => p.id === id))
      || new Set(auto_engine_order).size !== auto_engine_order.length) {
      throw new Error("Enter a list of supported engines, with each engine listed only once.")
    }
    await admin.saveRuntime({
      skills_dir: String(form.get("skills")).trim(),
      memory_mb: Number(form.get("memory")),
      cpus: Number(form.get("cpus")),
      idle_pause_minutes, idle_stop_minutes, auto_engine_order,
    })
  }

  return (
    <SettingsForm action="Save runtime" save={save}>
      <label>Skills Directory
        <Input name="skills" defaultValue={data.skills_dir} placeholder="Optional host directory" />
      </label>
      <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
        <label>Memory (MB)
          <Input type="number" name="memory" min={512} max={65536} defaultValue={data.memory_mb} required />
        </label>
        <label>CPUs
          <Input type="number" name="cpus" min={0.5} max={32} step="any" defaultValue={data.cpus} required />
        </label>
        <label>Idle Pause (min)
          <Input type="number" name="pause" min={1} defaultValue={data.idle_pause_minutes} required />
        </label>
        <label>Idle Stop (min)
          <Input type="number" name="stop" min={1} defaultValue={data.idle_stop_minutes} required />
        </label>
      </div>
      <label>Auto Engine Order
        <Input name="order" defaultValue={data.auto_engine_order.join(", ")} required spellCheck={false} />
        <span className="text-xs text-muted-foreground">List engines in order of preference · {providers.map(p => p.id).join(", ")}</span>
      </label>
    </SettingsForm>
  )
}

export function SystemSettings() {
  return (
    <div className="grid gap-5 [&_h3]:flex [&_h3]:items-center [&_h3]:gap-2 [&_h3]:text-base [&_h3]:font-semibold">
      <section className="space-y-4 rounded-xl border p-4 shadow-xs">
        <h3><Globe className="size-4" />Gateway Network</h3>
        <NetworkForm />
      </section>
      <section className="space-y-4 rounded-xl border p-4 shadow-xs">
        <h3><Server className="size-4" />Sandbox & Runtime</h3>
        <RuntimeForm />
      </section>
    </div>
  )
}
