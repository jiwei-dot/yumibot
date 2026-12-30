import type { User } from "@/api/types"
import { MyUsage } from "@/components/settings/MyUsage"
import type { Tab } from "@/components/settings/settingsRegistry"
import type { ModelSettings } from "./ProviderModelsSection"
import { GeneralSettings } from "@/components/settings/GeneralSettings"
import { SettingsShell } from "@/components/settings/SettingsShell"
import { LiveRealtimeSettings } from "./LiveRealtimeSettings"
import { NetworkSettings } from "./NetworkSettings"
import { PolicySwitches } from "./PolicySwitches"
import { ProviderHub } from "./ProviderHub"
import { RuntimeSettings } from "./RuntimeSettings"
import { UsageOverview } from "./UsageOverview"
import { UserQuotas } from "./UserQuotas"

interface Props extends ModelSettings {
  user: User
  close: () => void
  initialSection?: Tab
}

export default function AdminSettings({ user, close, reload, allowSelection, initialSection }: Props) {
  return (
    <SettingsShell isAdmin={user.role === "admin"} close={close} initialSection={initialSection}>{tab => {
      switch (tab) {
        case "General": return <GeneralSettings />
        case "Usage & limits": return <MyUsage />
        case "Providers": return <ProviderHub allowSelection={allowSelection} reload={reload} />
        case "Live voice": return <LiveRealtimeSettings />
        case "Access": return <PolicySwitches reload={reload} />
        case "Users & quotas": return <UserQuotas currentUserId={user.id} />
        case "Usage": return <UsageOverview />
        case "Runtime": return <RuntimeSettings />
        case "Network": return <NetworkSettings />
      }
    }}</SettingsShell>
  )
}
