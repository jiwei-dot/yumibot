import { useEffect, useState, type FormEvent } from "react"
import { Pencil, Plus, Trash2 } from "lucide-react"
import { admin } from "@/api/client"
import type { Account, Pool } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Confirm } from "@/components/ui/confirm"
import { Input } from "@/components/ui/input"
import { Separator } from "@/components/ui/separator"
import { reportError } from "@/lib/utils"
import { AccountForm } from "./AccountForm"
import { UserQuotas } from "./UserQuotas"

export function AccountPools() {
  const [pools, setPools] = useState<Pool[]>([])
  const [accounts, setAccounts] = useState<Account[]>([])
  const [editing, setEditing] = useState<Pool>()
  const [form, setForm] = useState<{ pool: Pool; account?: Account }>()
  const [busy, setBusy] = useState(false)

  function refresh() {
    setForm(undefined)
    setEditing(undefined)
    setBusy(true)
    Promise.all([admin.pools(), admin.accounts()]).then(([pools, accounts]) => {
      setPools(pools)
      setAccounts(accounts)
    }).catch(reportError).finally(() => setBusy(false))
  }
  useEffect(refresh, [])

  async function savePool(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    const el = e.currentTarget
    const name = String(new FormData(el).get("name")).trim()
    if (!name) return
    setBusy(true)
    try {
      await admin.savePool({ id: editing?.id ?? crypto.randomUUID(), name }, !!editing)
      el.reset()
      refresh()
    } catch (error) {
      reportError(error)
      setBusy(false)
    }
  }

  function deleteAction(kind: "accounts" | "pools", id: string) {
    const item = kind === "accounts" ? "account" : "pool"
    return (
      <Confirm title={`Delete this ${item}?`} description="This change is permanent." action="Delete"
        onConfirm={async () => { await admin.remove(kind, id); refresh() }}>
        <Button variant="ghost" aria-label={`Delete ${item}`} size="icon-xs"><Trash2 /></Button>
      </Confirm>
    )
  }

  return (
    <div className="space-y-5 text-sm">
      <h3 className="font-medium">Account pools</h3>
      <form key={editing?.id ?? "new"} className="flex gap-2" onSubmit={savePool}>
        <Input name="name" aria-label="Pool name" defaultValue={editing?.name} placeholder="Pool name" required />
        {editing && <Button type="button" variant="ghost" onClick={() => setEditing(undefined)}>Cancel</Button>}
        <Button disabled={busy}>{editing ? "Rename" : "Add pool"}</Button>
      </form>
      {pools.map(pool => (
        <section key={pool.id} className="space-y-3 rounded-xl border p-3">
          <div className="flex items-center gap-1">
            <h4 className="mr-auto truncate font-medium">{pool.name}</h4>
            <Button variant="ghost" size="icon-xs" aria-label="Rename pool" onClick={() => setEditing(pool)}><Pencil /></Button>
            {deleteAction("pools", pool.id)}
          </div>
          {accounts.filter(a => a.pool_id === pool.id).map(a => (
            <div key={a.id} className="flex items-center gap-1 text-muted-foreground">
              <div className="mr-auto min-w-0">
                <p className="truncate">{a.engine_family} · {a.auth_kind === "api_key" ? "API" : "Subscription"}</p>
                <p className="text-xs">{a.status} · Priority {a.priority} · {a.id.slice(0, 8)}</p>
              </div>
              <Button variant="ghost" size="icon-xs" aria-label="Edit account" onClick={() => setForm({ pool, account: a })}><Pencil /></Button>
              {deleteAction("accounts", a.id)}
            </div>
          ))}
          {form?.pool.id === pool.id ? (
            <AccountForm key={form.account?.id ?? "new"} {...form} cancel={() => setForm(undefined)} saved={refresh} />
          ) : (
            <Button variant="outline" size="sm" onClick={() => setForm({ pool })}><Plus /> Add account</Button>
          )}
        </section>
      ))}
      <Separator />
      <UserQuotas />
    </div>
  )
}
