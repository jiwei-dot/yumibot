import { useState } from "react"
import { admin } from "@/api/client"
import type { Account } from "@/api/types"
import { SettingsForm } from "@/components/settings/SettingsForm"
import { SettingsGroup, SettingsSection } from "@/components/settings/SettingsLayout"
import { ProviderOrder } from "./ProviderOrder"
import { providerFor, providers, type Provider } from "@/components/providers/providers"
import { useSettings } from "@/components/settings/useSettings"

export function AutoRoutingSection({ accounts }: { accounts: Account[] }) {
  const { data: runtime, setData, fallback } = useSettings(admin.runtime)
  const [draft, setDraft] = useState<Provider[]>()
  if (!runtime) return fallback

  const connected = new Set(accounts.filter(a => a.status === "healthy").map(a => a.engine_family))
  // Older orders may omit providers. Only the saved entries can route until Apply succeeds.
  const saved = runtime.auto_engine_order.map(providerFor).filter(p => p !== undefined)
  const active = saved.find(p => connected.has(p.engine))
  const original = [...new Set([...saved, ...providers])]
  const order = draft ?? original
  const dirty = order.some((provider, index) => provider !== original[index])
  const description = active
    ? `Auto currently routes to ${active.name} (first connected provider in order).`
    : connected.size
      ? "No connected provider is in the saved order. Move a connected provider up and apply changes."
      : "Connect at least one provider above to enable Auto routing."

  return (
    <SettingsForm dirty={dirty} reset={() => setDraft(undefined)} save={async () => {
      const next = { ...runtime, auto_engine_order: order.map(p => p.engine) }
      await admin.saveRuntime(next)
      setData(next)
      setDraft(undefined)
    }}>
      <SettingsSection title="Auto routing" target="order" description={<span role="status">{description}</span>}>
        <SettingsGroup>
          <ProviderOrder order={order} connected={connected} change={setDraft} />
        </SettingsGroup>
      </SettingsSection>
    </SettingsForm>
  )
}
