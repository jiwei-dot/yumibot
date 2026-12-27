import type { Tab } from "@/components/settings/settingsRegistry"
import type { ModelSettings } from "./ProviderModelsSection"
import { GeneralSettings } from "@/components/settings/GeneralSettings"
import { SettingsShell } from "@/components/settings/SettingsShell"
import { NetworkSettings } from "./NetworkSettings"
import { PolicySwitches } from "./PolicySwitches"
import { ProviderHub } from "./ProviderHub"
import { RuntimeSettings } from "./RuntimeSettings"
import { UsageOverview } from "./UsageOverview"
import { UserQuotas } from "./UserQuotas"

interface Props extends ModelSettings {
  close: () => void
  initialSection?: Tab
}

export default function AdminSettings({ close, reload, allowSelection, initialSection }: Props) {
  return (
    <SettingsShell close={close} initialSection={initialSection}>{tab => {
      switch (tab) {
        case "General": return <GeneralSettings />
        case "Providers": return <ProviderHub allowSelection={allowSelection} reload={reload} />
        case "Access": return <PolicySwitches reload={reload} />
        case "Users & quotas": return <UserQuotas />
        case "Usage": return <UsageOverview />
        case "Runtime": return <RuntimeSettings />
        case "Network": return <NetworkSettings />
      }
    }}</SettingsShell>
  )
}
