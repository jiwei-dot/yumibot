import { useEffect, useState, type FormEvent } from "react"
import { toast } from "sonner"
import { admin } from "@/api/client"
import type { User } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { reportError } from "@/lib/utils"

export function UserQuotas() {
  const [users, setUsers] = useState<User[]>([])
  const [selected, setSelected] = useState("")
  const [busy, setBusy] = useState(false)
  const user = users.find(u => u.id === selected)

  useEffect(() => {
    admin.users().then(({ users }) => {
      setUsers(users ?? [])
      setSelected(users?.[0]?.id ?? "")
    }).catch(reportError)
  }, [])

  async function save(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    const data = new FormData(e.currentTarget)
    const quota = {
      daily_api_micros: Math.round(Number(data.get("daily")) * 1e6),
      root_turn_api_micros: Math.round(Number(data.get("task")) * 1e6),
      requests_per_minute: Number(data.get("rate")),
    }
    setBusy(true)
    try {
      await admin.quota(selected, quota)
      setUsers(users.map(u => u.id === selected ? { ...u, quota } : u))
      toast.success("Limits updated")
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="space-y-3">
      <h3 className="font-medium">Per-user limits</h3>
      <select aria-label="User" className="h-9 w-full rounded-md border bg-background px-2" value={selected}
        disabled={busy} onChange={e => setSelected(e.target.value)}>
        {users.map(u => <option value={u.id} key={u.id}>{u.username} · {u.email}</option>)}
      </select>
      {user && <form key={selected} onSubmit={save} className="grid gap-3 sm:grid-cols-3">
        <label className="grid gap-1.5">Daily API ($)
          <Input name="daily" type="number" min={0} step="0.000001" defaultValue={(user.quota?.daily_api_micros ?? 0) / 1e6} required />
        </label>
        <label className="grid gap-1.5">Per task ($)
          <Input name="task" type="number" min={0} step="0.000001" defaultValue={(user.quota?.root_turn_api_micros ?? 0) / 1e6} required />
        </label>
        <label className="grid gap-1.5">Requests / min
          <Input name="rate" type="number" min={0} defaultValue={user.quota?.requests_per_minute ?? 0} required />
        </label>
        <Button className="w-fit" disabled={busy}>Save limits</Button>
      </form>}
    </section>
  )
}
