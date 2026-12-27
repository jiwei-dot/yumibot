import { useState } from "react"
import { admin } from "@/api/client"
import type { User, UserQuota } from "@/api/types"
import { SettingsGroup, SettingsSection } from "@/components/settings/SettingsLayout"
import { useSettings } from "@/components/settings/useSettings"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { limit, presetLabels } from "@/lib/usage"
import { reportError } from "@/lib/utils"
import { InvitesSection } from "./InvitesSection"
import { QuotaEditor } from "./QuotaEditor"

function summary(quota?: UserQuota) {
  if (!quota) return "Limits unavailable"
  const { rolling_5h_micros, rolling_7d_micros, requests_per_minute, max_active_roots } = quota
  return [
    `5h ${limit(rolling_5h_micros)}`, `7d ${limit(rolling_7d_micros)}`,
    `RPM ${limit(requests_per_minute, false)}`, `Tasks ${limit(max_active_roots, false)}`,
  ].join(" · ")
}

interface RowProps {
  user: User
  self: boolean
  defaults?: UserQuota
  update: (changes: Partial<User>) => void
}

function UserRow({ user, self, defaults, update }: RowProps) {
  const [busy, setBusy] = useState(false)
  const paused = (user.status ?? user.quota?.status) === "disabled"
  const quota = user.has_quota_override === false ? defaults : user.quota ?? defaults
  const preset = quota?.preset
  const legacyZero = user.has_quota_override === undefined && quota && !preset && quota.rolling_5h_micros == null &&
    !quota.daily_api_micros && !quota.root_turn_api_micros && !quota.requests_per_minute

  async function toggleStatus() {
    setBusy(true)
    try {
      const { user: changed } = await admin.setUserStatus(user.id, paused ? "active" : "disabled")
      update({ status: changed.status, ...(changed.quota && { quota: changed.quota }) })
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  return (
    <Collapsible data-slot="settings-disclosure">
      <div className="flex flex-wrap items-center gap-3 p-4">
        <CollapsibleTrigger className="min-w-0 flex-[1_1_16rem] space-y-1 rounded text-left wrap-anywhere focus-visible:ring-2 focus-visible:ring-ring">
          <span className="flex flex-wrap items-center gap-2 font-medium">
            {user.username}
            <Badge variant={paused ? "destructive" : "secondary"}>{paused ? "Paused" : "Active"}</Badge>
            {preset && <Badge variant="outline">{presetLabels[preset]}</Badge>}
          </span>
          <span className="block text-xs text-muted-foreground">
            {user.email}{user.has_quota_override === false ? " · Uses default limits" : legacyZero && " · Default or zero limits"}
          </span>
          <span className="block text-xs tabular-nums">{summary(quota)}</span>
        </CollapsibleTrigger>
        <div className="flex gap-2">
          <Button variant="ghost" size="sm" disabled={busy || (self && !paused)} onClick={toggleStatus}>
            {paused ? "Resume" : "Pause"}
          </Button>
          <CollapsibleTrigger asChild><Button variant="outline" size="sm" disabled={!quota}>Edit</Button></CollapsibleTrigger>
        </div>
      </div>
      <CollapsibleContent className="bg-muted/20 pb-3">
        {quota && <QuotaEditor personal quota={quota} save={async next => {
          const policy = { ...next, status: user.status ?? user.quota?.status }
          if (user.has_quota_override === false) delete policy.revision
          const result = await admin.quota(user.id, policy)
          update({ quota: result?.quota ?? policy, has_quota_override: true })
        }} inherit={user.has_quota_override ? async () => {
          await admin.resetQuota(user.id)
          update({ quota: undefined, has_quota_override: false })
        } : undefined} />}
      </CollapsibleContent>
    </Collapsible>
  )
}

export function UserQuotas({ currentUserId }: { currentUserId: string }) {
  const defaults = useSettings(admin.defaultQuota)
  const users = useSettings(admin.users)

  return (
    <>
      <InvitesSection />
      <SettingsSection title="Default limits" description="Applies to people without personal limits. Zero blocks an allowance. Budgets are in USD.">
        {defaults.data ? <QuotaEditor quota={defaults.data} save={async next => {
          await admin.saveDefaultQuota(next)
          defaults.setData(next)
        }} /> : defaults.fallback}
      </SettingsSection>
      <SettingsSection title="Personal limits" target="personal">
        <SettingsGroup>
          {!users.data ? users.fallback : users.data.users?.length ? users.data.users.map(user =>
            <UserRow key={user.id} self={user.id === currentUserId} user={user} defaults={defaults.data}
              update={changes => users.setData(current => current && ({
                users: current.users.map(item => item.id === user.id ? { ...item, ...changes } : item),
              }))} />
          ) : <p className="p-4 text-muted-foreground">No users yet.</p>}
        </SettingsGroup>
      </SettingsSection>
    </>
  )
}
