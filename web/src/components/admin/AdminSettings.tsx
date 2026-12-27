import { GeneralSettings } from "@/components/settings/GeneralSettings"
import { SettingsShell } from "@/components/settings/SettingsShell"
import { NetworkSettings } from "./NetworkSettings"
import { PolicySwitches } from "./PolicySwitches"
import { ProviderHub } from "./ProviderHub"
import { RuntimeSettings } from "./RuntimeSettings"
import { UsageOverview } from "./UsageOverview"
import { UserQuotas } from "./UserQuotas"

export default function AdminSettings({ close, reload }: { close: () => void; reload: () => Promise<void> }) {
  return (
    <SettingsShell close={close}>{tab => {
      switch (tab) {
        case "General": return <GeneralSettings />
        case "Providers": return <ProviderHub />
        case "Access": return <PolicySwitches reload={reload} />
        case "Users & quotas": return <UserQuotas />
        case "Usage": return <UsageOverview />
        case "Runtime": return <RuntimeSettings />
        case "Network": return <NetworkSettings />
      }
    }}</SettingsShell>
  )
}
