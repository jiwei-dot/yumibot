import { useEffect, useState } from "react"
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
  const [status, setStatus] = useState<"Saving…" | "Saved" | "">("")
  const busy = status === "Saving…"

  useEffect(() => {
    if (status !== "Saved") return
    const timer = window.setTimeout(() => setStatus(""), 2000)
    return () => window.clearTimeout(timer)
  }, [status])

  async function save(change: Partial<NonNullable<typeof data>>) {
    if (!data || busy) return
    const next = { ...data, ...change }
    setData(next)
    setStatus("Saving…")
    try {
      await admin.savePolicy(next)
    } catch (error) {
      setData(data)
      setStatus("")
      reportError(error)
      return
    }
    if (change.allowed_models) setDraft(undefined)
    // A failed bootstrap refresh doesn't undo a successful PUT.
    await reload().catch(reportError)
    setStatus("Saved")
  }

  if (!data) return fallback
  const { policy } = data
  const models = (data.allowed_models ?? []).join("\n")

  return (
    <div className="space-y-6">
      <SettingSection title={<span className="flex items-center justify-between">
        Chat permissions
        <span role="status" className="text-xs font-normal text-muted-foreground">{status}</span>
      </span>}>
        {switches.map(([key, title, hint]) => (
          <SettingRow key={key} htmlFor={key} title={title} description={hint}
            control={<Switch id={key} checked={policy[key]} disabled={busy}
              onCheckedChange={checked => save({ policy: { ...policy, [key]: checked } })} />} />
        ))}
      </SettingSection>
      {policy.allow_model_selection && (
        <SettingSection title="Model choices">
          <SettingRow htmlFor="allowed-models" title="Allowed models"
            description="Enter one model ID per line. Auto stays available."
            control={<div className="grid w-64 max-w-full justify-items-end gap-2">
              <Textarea id="allowed-models" value={draft ?? models} disabled={busy} rows={4}
                onChange={e => setDraft(e.target.value)} className="font-mono" />
              {draft !== undefined && draft !== models && (
                <Button size="sm" disabled={busy} onClick={() => {
                  const allowed_models = [...new Set(draft.split(/[,\n]/).map(model => model.trim()).filter(Boolean))]
                  void save({ allowed_models })
                }}>Save models</Button>
              )}
            </div>} />
        </SettingSection>
      )}
    </div>
  )
}
