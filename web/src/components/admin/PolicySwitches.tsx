import { admin } from "@/api/client"
import type { Policy } from "@/api/types"
import { Switch } from "@/components/ui/switch"
import { useSaveFeedback } from "@/components/settings/SaveFeedback"
import { SettingsGroup, SettingsRow, SettingsSection } from "@/components/settings/SettingsLayout"
import { reportError } from "@/lib/utils"
import { useSettings } from "@/components/settings/useSettings"

export function PolicySwitches({ reload }: { reload: () => Promise<void> }) {
  const { data, setData, fallback } = useSettings(admin.policy)
  const { busy, commit, feedback } = useSaveFeedback()
  if (!data) return fallback

  const { policy } = data

  function save(policy: Policy) {
    if (!data) return
    const next = { policy }
    void commit(async () => {
      setData(next)
      try {
        await admin.savePolicy(next)
      } catch (error) {
        setData(data)
        throw error
      }
      // A failed bootstrap refresh doesn't undo a successful PUT.
      await reload().catch(reportError)
    })
  }

  function toggle(key: keyof Policy) {
    return <Switch id={key} checked={policy[key]} disabled={busy}
      onCheckedChange={checked => save({ ...policy, [key]: checked })} />
  }

  return (
    <SettingsSection title="Chat permissions" action={feedback}>
      <SettingsGroup>
        <SettingsRow htmlFor="allow_model_selection" title="Model selection"
          target="selection"
          description="Let people choose a model. When off, Yumi chooses automatically."
          control={toggle("allow_model_selection")} />
        <SettingsRow htmlFor="show_execution_details" title="Execution details" target="details"
          description="Show task steps, model names, and technical details." control={toggle("show_execution_details")} />
        <SettingsRow htmlFor="allow_multi_agent" title="Multiple agents" target="agents"
          description="Allow Yumi to delegate parts of a task." control={toggle("allow_multi_agent")} />
      </SettingsGroup>
    </SettingsSection>
  )
}
