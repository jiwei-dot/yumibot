import { useState, type FormEvent } from "react"
import { Pencil, Plus, Trash2 } from "lucide-react"
import { admin } from "@/api/client"
import type { Account, AccountTest, Pool } from "@/api/types"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Confirm } from "@/components/ui/confirm"
import { Input } from "@/components/ui/input"
import { reportError } from "@/lib/utils"
import { providers } from "./providers"

interface Props {
  pools: Pool[]
  accounts: Account[]
  edit: (account: Account) => void
  refresh: () => void
}

function TestAccount({ id }: { id: string }) {
  const [result, setResult] = useState<AccountTest>()
  const [busy, setBusy] = useState(false)

  async function test() {
    setBusy(true)
    setResult(undefined)
    try {
      setResult(await admin.testAccount(id))
    } catch {
      setResult({ ok: false, message: "Test failed. Try again.", latency_ms: 0, status_code: 0 })
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="flex min-w-0 flex-wrap items-center gap-2">
      <Button variant="outline" size="xs" disabled={busy} onClick={test}>{busy ? "Testing…" : "Test"}</Button>
      <span role="status" className="min-w-0 text-xs">
        {result && (result.ok
          ? <Badge className="bg-emerald-500/10 text-emerald-700 dark:text-emerald-400">OK · {result.latency_ms}ms</Badge>
          : <span className="text-destructive wrap-anywhere">
            {result.status_code > 0 && `HTTP ${result.status_code} · `}{result.message || "Connection failed"}
          </span>)}
      </span>
    </div>
  )
}

export function AccountPools({ pools, accounts, edit, refresh }: Props) {
  const [editing, setEditing] = useState<Pool>()
  const [busy, setBusy] = useState(false)

  async function savePool(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    const name = String(new FormData(e.currentTarget).get("name")).trim()
    if (!name || !editing) return
    setBusy(true)
    try {
      await admin.savePool({ id: editing.id || crypto.randomUUID(), name }, !!editing.id)
      refresh()
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  function deleteAction(kind: "accounts" | "pools", id: string) {
    const item = kind === "accounts" ? "account" : "pool"
    return (
      <Confirm title={`Delete this ${item}?`} description="This change is permanent." action="Delete"
        onConfirm={async () => { await admin.remove(kind, id); refresh() }}>
        <Button variant="ghost" aria-label={`Delete ${item}`} size="icon-sm"><Trash2 /></Button>
      </Confirm>
    )
  }

  return (
    <section className="space-y-3">
      <header className="flex items-center justify-between">
        <h3 className="text-base font-semibold tracking-tight">Account pools</h3>
        <Button size="sm" variant="outline" onClick={() => setEditing({ id: "", name: "" })}><Plus /> Add pool</Button>
      </header>
      {editing && <form key={editing.id} className="flex gap-2" onSubmit={savePool}>
        <Input autoFocus name="name" aria-label="Pool name" defaultValue={editing.name} placeholder="Pool name" required />
        <Button type="button" variant="ghost" disabled={busy} onClick={() => setEditing(undefined)}>Cancel</Button>
        <Button disabled={busy}>{editing.id ? "Rename" : "Create"}</Button>
      </form>}
      {!pools.length && <p className="rounded-xl border border-dashed p-4 text-muted-foreground">
        Connect your first provider to create the Default pool automatically.
      </p>}
      {pools.map(pool => (
        <section key={pool.id} className="divide-y overflow-hidden rounded-xl border">
          <div className="flex items-center gap-1 bg-muted px-3 py-1.5">
            <h4 className="mr-auto truncate font-medium">{pool.name}</h4>
            <Button variant="ghost" size="icon-sm" aria-label="Rename pool" onClick={() => setEditing(pool)}><Pencil /></Button>
            {deleteAction("pools", pool.id)}
          </div>
          {accounts.filter(a => a.pool_id === pool.id).map(a => (
            <div key={a.id} className="flex flex-wrap items-center gap-2 p-3">
              <div className="mr-auto min-w-0">
                <p className="font-medium">{providers.find(p => p.id === a.engine_family)?.name ?? a.engine_family}
                  <span className="text-muted-foreground"> · {a.auth_kind === "api_key" ? "API Key" : "Subscription"}</span>
                </p>
                <p className="text-xs text-muted-foreground">{a.status} · Priority {a.priority} · {a.id.slice(0, 8)}</p>
              </div>
              <TestAccount id={a.id} />
              <div className="flex">
                <Button variant="ghost" size="icon-sm" aria-label="Edit account" onClick={() => edit(a)}><Pencil /></Button>
                {deleteAction("accounts", a.id)}
              </div>
            </div>
          ))}
        </section>
      ))}
    </section>
  )
}
