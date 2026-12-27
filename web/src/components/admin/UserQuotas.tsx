import { useId, useState } from "react"
import { ChevronRight } from "lucide-react"
import { admin } from "@/api/client"
import type { Quota, User } from "@/api/types"
import { SettingsForm } from "@/components/settings/SettingsForm"
import { SettingsGroup, SettingsRow, SettingsSection } from "@/components/settings/SettingsLayout"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { InvitesSection } from "./InvitesSection"
import { UnitInput } from "./UnitInput"
import { useSettings } from "./useSettings"

const limits = [
  ["daily", "Daily API budget", "Maximum API spending per person each day.", "/ day"],
  ["task", "API budget per task", "Includes any work Yumi delegates.", "/ task"],
  ["rate", "Request limit", "How often Yumi can call a provider.", "req / min"],
] as const

interface FormProps {
  quota: Quota
  user?: User
  saved: (quota: Quota) => void
  inherit?: () => Promise<void>
}

function QuotaForm({ quota, user, saved, inherit }: FormProps) {
  const id = useId()
  const [draft, setDraft] = useState<Record<string, string>>({})
  const original = {
    daily: quota.daily_api_micros / 1e6, task: quota.root_turn_api_micros / 1e6, rate: quota.requests_per_minute,
  }
  const fields = { ...original, ...draft }
  const dirty = limits.some(([key]) => draft[key] === "" || Number(fields[key]) !== original[key])

  async function save() {
    const next = {
      daily_api_micros: Math.round(Number(fields.daily) * 1e6),
      root_turn_api_micros: Math.round(Number(fields.task) * 1e6),
      requests_per_minute: Number(fields.rate),
    }
    if (user) await admin.quota(user.id, next)
    else await admin.saveDefaultQuota(next)
    saved(next)
    setDraft({})
  }

  return (
    <SettingsForm dirty={dirty} reset={() => setDraft({})} action={user ? "Apply personal limits" : undefined}
      save={save} inherit={inherit && (async () => { await inherit(); setDraft({}) })}>
      <SettingsGroup variant={user ? "flat" : undefined}>
        {limits.map(([key, title, description, unit]) => (
          <SettingsRow key={key} target={user ? undefined : key} htmlFor={id + key} title={title} description={description}
            control={<UnitInput id={id + key} name={key} currency={key !== "rate"} unit={unit}
              min={0} step={key === "rate" ? 1 : "0.000001"} value={fields[key]}
              onChange={e => setDraft({ ...draft, [key]: e.target.value })} />} />
        ))}
      </SettingsGroup>
    </SettingsForm>
  )
}

function summary({ has_quota_override, quota }: User) {
  if (has_quota_override === false) return "Uses default limits"
  if (!quota) return "Limits unavailable"
  const { daily_api_micros, root_turn_api_micros, requests_per_minute } = quota
  if (has_quota_override === undefined && !daily_api_micros && !root_turn_api_micros && !requests_per_minute) {
    return "Default or zero limits"
  }
  return `$${daily_api_micros / 1e6} / day · $${root_turn_api_micros / 1e6} / task · ${requests_per_minute} req / min`
}

export function UserQuotas() {
  const defaults = useSettings(admin.defaultQuota)
  const users = useSettings(admin.users)

  function updateUser(id: string, quota?: Quota) {
    users.setData(current => current && ({
      users: current.users.map(user => user.id === id ? {
        ...user, quota, has_quota_override: user.has_quota_override === undefined ? undefined : !!quota,
      } : user),
    }))
  }

  return (
    <>
      <InvitesSection />
      <SettingsSection title="Default limits" description="These apply to everyone without personal limits. Zero blocks that allowance.">
        {defaults.data ? <QuotaForm quota={defaults.data} saved={defaults.setData} /> : defaults.fallback}
      </SettingsSection>
      <SettingsSection title="Personal limits" target="personal">
        <SettingsGroup>
          {!users.data ? users.fallback : users.data.users?.length ? users.data.users.map(user => {
            const quota = user.has_quota_override === false ? defaults.data : user.quota ?? defaults.data
            return (
              <Collapsible key={user.id} data-slot="settings-disclosure">
                <CollapsibleTrigger className="group flex w-full items-center gap-3 rounded-lg px-3 py-3 text-left outline-none hover:bg-muted/40 focus-visible:ring-2 focus-visible:ring-ring/50 sm:px-4">
                  <ChevronRight className="size-4 shrink-0 text-muted-foreground transition-transform group-data-[state=open]:rotate-90" />
                  <span className="flex min-w-0 flex-1 flex-wrap items-center justify-between gap-2">
                    <span className="min-w-0 text-sm font-medium wrap-anywhere">{user.username}
                      <span className="block text-xs leading-[18px] font-normal text-muted-foreground">{user.email}</span>
                    </span>
                    <span className="text-xs text-muted-foreground tabular-nums">{summary(user)}</span>
                  </span>
                </CollapsibleTrigger>
                <CollapsibleContent className="bg-muted/20 pb-3">
                  {quota ? <QuotaForm user={user} quota={quota} saved={next => updateUser(user.id, next)}
                    inherit={user.has_quota_override ? async () => {
                      await admin.resetQuota(user.id)
                      updateUser(user.id)
                    } : undefined} /> : defaults.fallback}
                </CollapsibleContent>
              </Collapsible>
            )
          }) : <p className="p-4 text-muted-foreground">No users yet.</p>}
        </SettingsGroup>
      </SettingsSection>
    </>
  )
}
