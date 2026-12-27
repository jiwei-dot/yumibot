import { useState } from "react"
import { toast } from "sonner"
import { admin } from "@/api/client"
import { Switch } from "@/components/ui/switch"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/textarea"
import { reportError } from "@/lib/utils"
import { useSettings } from "./useSettings"

const switches = [
  ["allow_model_selection", "Model selection", "Let people choose a model from the list below."],
  ["show_execution_details", "Execution details", "Show task steps, model names, and technical details."],
  ["allow_multi_agent", "Multiple agents", "Allow Yumi to delegate parts of a task."],
] as const

export function PolicySwitches({ reload }: { reload: () => Promise<void> }) {
  const { data, setData, fallback } = useSettings(admin.policy)
  const [draft, setDraft] = useState<string>()
  const [busy, setBusy] = useState(false)

  const models = draft ?? (data?.allowed_models ?? []).join("\n")

  async function save() {
    if (!data) return
    const { policy } = data
    const allowed_models = [...new Set(models.split(/[,\n]/).map(model => model.trim()).filter(Boolean))]
    setBusy(true)
    try {
      await admin.savePolicy({ policy, allowed_models })
      await reload()
      toast.success("Access settings saved")
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  if (!data) return fallback
  const { policy } = data
  return (
    <div className="space-y-6">
      <div className="divide-y rounded-xl border shadow-xs">
        {switches.map(([key, title, hint]) => (
          <label key={key} className="flex items-center justify-between gap-6 p-4 text-sm">
            <span><span className="block font-medium">{title}</span>
              <span className="text-muted-foreground">{hint}</span>
            </span>
            <Switch checked={policy[key]} disabled={busy}
              onCheckedChange={checked => setData({ ...data, policy: { ...policy, [key]: checked } })} />
          </label>
        ))}
      </div>
      <label className="grid gap-2 text-sm font-medium">Allowed models
        <Textarea value={models} disabled={busy} rows={5} placeholder="One model ID per line"
          onChange={e => setDraft(e.target.value)} className="min-h-28 font-mono font-normal" />
      </label>
      <Button disabled={busy} onClick={save}>Save changes</Button>
    </div>
  )
}
