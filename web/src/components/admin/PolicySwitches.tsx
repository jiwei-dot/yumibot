import { useEffect, useState } from "react"
import { toast } from "sonner"
import { admin } from "@/api/client"
import type { Policy } from "@/api/types"
import { Switch } from "@/components/ui/switch"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/textarea"
import { reportError } from "@/lib/utils"

const switches = [
  ["allow_model_selection", "Model selection", "Let people choose a model from the list below."],
  ["show_execution_details", "Execution details", "Show task steps, model names, and technical details."],
  ["allow_multi_agent", "Multiple agents", "Allow Yumi to delegate parts of a task."],
] as const

export function PolicySwitches({ reload }: { reload: () => Promise<void> }) {
  const [policy, setPolicy] = useState<Policy>()
  const [models, setModels] = useState("")
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    admin.policy().then(data => {
      setModels((data.allowed_models ?? []).join("\n"))
      setPolicy(data.policy)
    }).catch(reportError)
  }, [])

  async function save() {
    if (!policy) return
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

  if (!policy) return <p className="text-sm text-muted-foreground">Loading settings…</p>
  return (
    <div className="space-y-6">
      {switches.map(([key, title, hint]) => (
        <label key={key} className="flex items-center justify-between gap-6 text-sm">
          <span><span className="block font-medium">{title}</span>
            <span className="text-muted-foreground">{hint}</span>
          </span>
          <Switch checked={policy[key]} disabled={busy} onCheckedChange={checked => setPolicy({ ...policy, [key]: checked })} />
        </label>
      ))}
      <label className="grid gap-2 text-sm font-medium">Allowed models
        <Textarea value={models} disabled={busy} rows={5} placeholder="One model ID per line"
          onChange={e => setModels(e.target.value)} className="min-h-28 font-mono font-normal" />
      </label>
      <Button disabled={busy} onClick={save}>Save changes</Button>
    </div>
  )
}
