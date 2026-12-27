import { useContext, useState } from "react"
import { admin } from "@/api/client"
import type { Policy } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import { useSaveFeedback } from "@/components/settings/SaveFeedback"
import { SearchDestination, SettingsGroup, SettingsRow, SettingsSection } from "@/components/settings/SettingsLayout"
import { reportError } from "@/lib/utils"
import { useSettings } from "./useSettings"

export function PolicySwitches({ reload }: { reload: () => Promise<void> }) {
  const { data, setData, fallback } = useSettings(admin.policy)
  const [draft, setDraft] = useState<string>()
  const { busy, commit, feedback } = useSaveFeedback()
  const { target } = useContext(SearchDestination)
  if (!data) return fallback

  const { policy } = data
  const models = (data.allowed_models ?? []).join("\n")
  const allowed_models = [...new Set((draft ?? models).split(/[,\n]/).map(model => model.trim()).filter(Boolean))]

  function save(change: Partial<NonNullable<typeof data>>) {
    if (!data) return
    const next = { ...data, ...change }
    void commit(async () => {
      setData(next)
      try {
        await admin.savePolicy(next)
      } catch (error) {
        setData(data)
        throw error
      }
      if (change.allowed_models) setDraft(undefined)
      // A failed bootstrap refresh doesn't undo a successful PUT.
      await reload().catch(reportError)
    })
  }

  function toggle(key: keyof Policy) {
    return <Switch id={key} checked={policy[key]} disabled={busy}
      onCheckedChange={checked => save({ policy: { ...policy, [key]: checked } })} />
  }

  return (
    <SettingsSection title="Chat permissions" action={feedback}>
      <SettingsGroup>
        <SettingsRow htmlFor="allow_model_selection" title="Model selection"
          target={!policy.allow_model_selection && target === "models" ? "models" : "selection"}
          description="Let people choose a model. When off, Yumi chooses automatically."
          control={toggle("allow_model_selection")} />
        {policy.allow_model_selection && (
          <SettingsRow htmlFor="allowed-models" title="Allowed models" target="models"
            description="Enter one model ID per line. Auto stays available."
            control={<div className="grid w-72 max-w-full justify-items-end gap-2">
              <Textarea id="allowed-models" value={draft ?? models} disabled={busy} rows={4}
                onChange={e => setDraft(e.target.value)} />
              {allowed_models.join("\n") !== models && (
                <Button disabled={busy} onClick={() => save({ allowed_models })}>Save models</Button>
              )}
            </div>} />
        )}
        <SettingsRow htmlFor="show_execution_details" title="Execution details" target="details"
          description="Show task steps, model names, and technical details." control={toggle("show_execution_details")} />
        <SettingsRow htmlFor="allow_multi_agent" title="Multiple agents" target="agents"
          description="Allow Yumi to delegate parts of a task." control={toggle("allow_multi_agent")} />
      </SettingsGroup>
    </SettingsSection>
  )
}
