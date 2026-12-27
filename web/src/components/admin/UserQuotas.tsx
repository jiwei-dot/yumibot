import { useId, useState, type FormEvent } from "react"
import { ChevronDown } from "lucide-react"
import { toast } from "sonner"
import { admin } from "@/api/client"
import type { Quota, User } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { reportError } from "@/lib/utils"
import { SettingRow, SettingSection } from "./SettingSection"
import { UnitInput } from "./UnitInput"
import { useSettings } from "./useSettings"

function QuotaForm({ quota, user, saved }: { quota: Quota; user?: User; saved: (quota: Quota) => void }) {
  const id = useId()
  const [busy, setBusy] = useState(false)

  async function save(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    const data = new FormData(e.currentTarget)
    const next = {
      daily_api_micros: Math.round(Number(data.get("daily")) * 1e6),
      root_turn_api_micros: Math.round(Number(data.get("task")) * 1e6),
      requests_per_minute: Number(data.get("rate")),
    }
    setBusy(true)
    try {
      if (user) await admin.quota(user.id, next)
      else await admin.saveDefaultQuota(next)
      saved(next)
      toast.success(user ? "User quota saved" : "Default quota saved")
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  return (
    <form onSubmit={save}>
      <fieldset disabled={busy} className="min-w-0 divide-y">
        <SettingRow htmlFor={id + "daily"} title="Daily budget" description="Maximum API spending per person each day."
          control={<UnitInput id={id + "daily"} name="daily" currency unit="/ day" min={0} step="0.000001"
            defaultValue={quota.daily_api_micros / 1e6} />} />
        <SettingRow htmlFor={id + "task"} title="Task budget" description="Includes any work Yumi delegates."
          control={<UnitInput id={id + "task"} name="task" currency unit="/ task" min={0} step="0.000001"
            defaultValue={quota.root_turn_api_micros / 1e6} />} />
        <SettingRow htmlFor={id + "rate"} title="Request limit" description="How often Yumi can call a provider."
          control={<UnitInput id={id + "rate"} name="rate" unit="req / min" min={0}
            defaultValue={quota.requests_per_minute} />} />
        <div className="flex justify-end px-4 py-3">
          <Button size="sm">{user ? "Save override" : "Save default"}</Button>
        </div>
      </fieldset>
    </form>
  )
}

function summary(quota?: Quota) {
  if (!quota) return "Default"
  const { daily_api_micros, root_turn_api_micros, requests_per_minute } = quota
  // The users endpoint also encodes missing overrides as an all-zero quota.
  if (!daily_api_micros && !root_turn_api_micros && !requests_per_minute) return "Default or zero override"
  return `$${daily_api_micros / 1e6} / day · $${root_turn_api_micros / 1e6} / task · ${requests_per_minute} req / min`
}

export function UserQuotas() {
  const defaults = useSettings(admin.defaultQuota)
  const users = useSettings(admin.users)

  function updateUser(id: string, quota: Quota) {
    users.setData(current => current && ({
      users: current.users.map(user => user.id === id ? { ...user, quota } : user),
    }))
  }

  return (
    <div className="space-y-6">
      <SettingSection title="Default limits" description="These apply to everyone without a personal limit. Set a limit to zero to block that allowance.">
        {defaults.data ? <QuotaForm quota={defaults.data} saved={defaults.setData} /> : defaults.fallback}
      </SettingSection>
      <SettingSection title="Personal limits" description="Expand a person’s settings to override the defaults.">
        {!users.data ? users.fallback : users.data.users?.length ? users.data.users.map(user => {
          const quota = user.quota ?? defaults.data
          return (
            <Collapsible key={user.id}>
              <SettingRow title={user.username} description={<>
                <p>{user.email}</p><p className="font-mono tabular-nums">{summary(user.quota)}</p>
              </>} control={<CollapsibleTrigger asChild>
                <Button variant="outline" size="sm" className="group" aria-label={`Edit limits for ${user.username}`}>
                  Edit <ChevronDown className="transition-transform group-data-[state=open]:rotate-180" />
                </Button>
              </CollapsibleTrigger>} />
              <CollapsibleContent className="border-t bg-muted/30">
                {quota ? <QuotaForm user={user} quota={quota} saved={next => updateUser(user.id, next)} /> : defaults.fallback}
              </CollapsibleContent>
            </Collapsible>
          )
        }) : <p className="p-4 text-muted-foreground">No users yet.</p>}
      </SettingSection>
    </div>
  )
}
