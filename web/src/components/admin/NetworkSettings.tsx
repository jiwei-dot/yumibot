import { useState } from "react"
import { admin } from "@/api/client"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"
import { AdvancedSettings } from "@/components/settings/AdvancedSettings"
import { SettingsForm } from "@/components/settings/SettingsForm"
import { SettingsGroup, SettingsRow, SettingsSection } from "@/components/settings/SettingsLayout"
import { useSettings } from "@/components/settings/useSettings"

export function NetworkSettings() {
  const { data, setData, fallback } = useSettings(admin.network)
  const [proxy, setProxy] = useState<string>()
  const [hosts, setHosts] = useState<string>()
  if (!data) return fallback

  const domains = data.default_hosts ?? []
  const original = (data.allowed_hosts ?? []).join("\n")
  const outbound_proxy = (proxy ?? data.outbound_proxy).trim()
  const allowed_hosts = [...new Set((hosts ?? original).split(/[,\s]+/).filter(Boolean))]
  const dirty = outbound_proxy !== data.outbound_proxy || allowed_hosts.join("\n") !== original

  function reset() {
    setHosts(undefined)
    setProxy(undefined)
  }

  return (
    <SettingsForm dirty={dirty} reset={reset} save={async () => {
      await admin.saveNetwork({ outbound_proxy, allowed_hosts })
      setData({ ...data, outbound_proxy, allowed_hosts })
      reset()
    }}>
      <SettingsSection title="Provider connections">
        <SettingsGroup>
          <SettingsRow title="Outbound proxy" htmlFor="proxy" target="proxy"
            description="Include the port. Leave blank to connect directly."
            control={<Input id="proxy" className="w-72 max-w-full" type="url" name="proxy" autoComplete="off"
              value={proxy ?? data.outbound_proxy} onChange={e => setProxy(e.target.value)} placeholder="http://proxy.example.com:3128" />} />
          <SettingsRow title="Additional allowed domains" htmlFor="hosts" target="hosts"
            description="Allow connections to other provider domains."
            control={<Textarea id="hosts" className="w-72 max-w-full" name="hosts" placeholder="One domain per line"
              value={hosts ?? original} onChange={e => setHosts(e.target.value)} />} />
          <AdvancedSettings target="domains" title={<>Default domains <span className="tabular-nums">{domains.length}</span></>}>
            <SettingsGroup variant="flat">
              <SettingsRow target="domains" title="Built-in domains" description="These domains are always allowed."
                control={<ul className="w-72 max-w-full text-xs leading-5 wrap-anywhere text-muted-foreground">
                  {domains.map(domain => <li key={domain}>{domain}</li>)}
                </ul>} />
            </SettingsGroup>
          </AdvancedSettings>
        </SettingsGroup>
      </SettingsSection>
    </SettingsForm>
  )
}
