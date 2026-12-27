import { useState } from "react"
import { toast } from "sonner"
import { admin } from "@/api/client"
import { Switch } from "@/components/ui/switch"
import { Button } from "@/components/ui/button"
import { Textarea } from "@/components/ui/textarea"
import { reportError } from "@/lib/utils"
import { SettingRow, SettingSection } from "./SettingSection"
import { useSettings } from "./useSettings"

const switches = [
  ["allow_model_selection", "Model selection", "Let people choose a model. When off, Yumi chooses automatically."],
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
      <SettingSection title="Chat permissions">
        {switches.map(([key, title, hint]) => (
          <SettingRow key={key} htmlFor={key} title={title} description={hint}
            control={<Switch id={key} checked={policy[key]} disabled={busy}
              onCheckedChange={checked => setData({ ...data, policy: { ...policy, [key]: checked } })} />} />
        ))}
      </SettingSection>
      {policy.allow_model_selection && (
        <SettingSection title="Model choices">
          <SettingRow htmlFor="allowed-models" title="Allowed models"
            description="Enter one model ID per line. Auto stays available."
            control={<Textarea id="allowed-models" value={models} disabled={busy} rows={4}
              onChange={e => setDraft(e.target.value)} className="w-64 max-w-full font-mono" />} />
        </SettingSection>
      )}
      <div className="flex justify-end">
        <Button size="sm" disabled={busy} onClick={save}>Save changes</Button>
      </div>
    </div>
  )
}
