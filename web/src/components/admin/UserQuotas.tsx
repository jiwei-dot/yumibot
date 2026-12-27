import { useState, type FormEvent } from "react"
import { ChevronDown } from "lucide-react"
import { toast } from "sonner"
import { admin } from "@/api/client"
import type { Quota, User } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { Input } from "@/components/ui/input"
import { reportError } from "@/lib/utils"
import { useSettings } from "./useSettings"

function QuotaForm({ quota, user, saved }: { quota: Quota; user?: User; saved: (quota: Quota) => void }) {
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
      <fieldset disabled={busy} className="grid min-w-0 gap-3 sm:grid-cols-3 [&_label]:grid [&_label]:gap-1.5">
        <label>Daily API ($)
          <Input name="daily" type="number" min={0} step="0.000001" defaultValue={quota.daily_api_micros / 1e6} required />
        </label>
        <label>Per task ($)
          <Input name="task" type="number" min={0} step="0.000001" defaultValue={quota.root_turn_api_micros / 1e6} required />
        </label>
        <label>Requests / min
          <Input name="rate" type="number" min={0} defaultValue={quota.requests_per_minute} required />
        </label>
        <Button className="w-fit" size="sm">{user ? "Save override" : "Save default"}</Button>
      </fieldset>
    </form>
  )
}

function summary(quota?: Quota) {
  if (!quota) return "Default"
  const { daily_api_micros, root_turn_api_micros, requests_per_minute } = quota
  // The users endpoint also encodes missing overrides as an all-zero quota.
  if (!daily_api_micros && !root_turn_api_micros && !requests_per_minute) return "Default or zero override"
  return `$${daily_api_micros / 1e6}/day · $${root_turn_api_micros / 1e6}/task · ${requests_per_minute}/min`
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
      <section className="space-y-4 rounded-xl border p-4 shadow-xs">
        <header>
          <h3 className="text-base font-semibold tracking-tight">Default quota for new users</h3>
          <p className="text-muted-foreground">These limits apply individually to users without overrides. Zero blocks that allowance.</p>
        </header>
        {defaults.data ? <QuotaForm quota={defaults.data} saved={defaults.setData} /> : defaults.fallback}
      </section>
      <section className="space-y-3">
        <h3 className="text-base font-semibold tracking-tight">Per-user overrides</h3>
        {!users.data ? users.fallback : <div className="divide-y rounded-xl border">
          {users.data.users?.map(user => {
            const quota = user.quota ?? defaults.data
            return (
              <Collapsible key={user.id}>
                <CollapsibleTrigger className="group flex w-full flex-wrap items-center gap-3 p-4 text-left hover:bg-muted">
                  <span className="mr-auto min-w-0">
                    <span className="block truncate font-medium">{user.username}</span>
                    <span className="block truncate text-xs text-muted-foreground">{user.email}</span>
                  </span>
                  <span className="text-xs text-muted-foreground tabular-nums">
                    {summary(user.quota)}
                  </span>
                  <ChevronDown className="size-4 transition-transform group-data-[state=open]:rotate-180" />
                </CollapsibleTrigger>
                <CollapsibleContent className="p-4 pt-1">
                  {quota ? <QuotaForm user={user} quota={quota} saved={next => updateUser(user.id, next)} /> : defaults.fallback}
                </CollapsibleContent>
              </Collapsible>
            )
          })}
        </div>}
      </section>
    </div>
  )
}
