import { useState, type FormEvent } from "react"
import { Pencil, Plus, Trash2 } from "lucide-react"
import { admin } from "@/api/client"
import type { Account, Pool } from "@/api/types"
import { Button } from "@/components/ui/button"
import { AdvancedSettings } from "@/components/settings/AdvancedSettings"
import { Confirm } from "@/components/ui/confirm"
import { Input } from "@/components/ui/input"
import { reportError } from "@/lib/utils"
import { SettingsGroup, SettingsRow } from "@/components/settings/SettingsLayout"

interface Props {
  pools: Pool[]
  accounts: Account[]
  refresh: () => void
}

export function AccountPools({ pools, accounts, refresh }: Props) {
  const [editing, setEditing] = useState<Pool>()
  const [busy, setBusy] = useState(false)

  async function savePool(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    const name = String(new FormData(e.currentTarget).get("name")).trim()
    if (!name || !editing) return
    setBusy(true)
    try {
      await admin.savePool({ id: editing.id || crypto.randomUUID(), name }, !!editing.id)
      setEditing(undefined)
      refresh()
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  return (
    <AdvancedSettings title="Account pools" target="pools" focusTrigger>
      <SettingsGroup variant="flat">
        {pools.map(pool => (
          <SettingsRow key={pool.id} title={pool.name}
            description={`Accounts in this pool · ${accounts.filter(a => a.pool_id === pool.id).length}`}
            control={<div className="flex">
              <Button variant="ghost" size="icon-sm" aria-label={`Rename ${pool.name}`} onClick={() => setEditing(pool)}>
                <Pencil />
              </Button>
              <Confirm title={`Delete ${pool.name}?`} description="This change is permanent." action="Delete"
                onConfirm={async () => { await admin.remove("pools", pool.id); refresh() }}>
                <Button variant="ghost" aria-label={`Delete ${pool.name}`} size="icon-sm"><Trash2 /></Button>
              </Confirm>
            </div>} />
        ))}
        <div className="px-4 py-3">
          {editing ? <form key={editing.id} className="flex flex-wrap gap-2" onSubmit={savePool}>
            <Input autoFocus className="flex-[1_1_10rem]" name="name" aria-label="Pool name"
              defaultValue={editing.name} placeholder="Pool name" required />
            <Button type="button" variant="ghost" disabled={busy} onClick={() => setEditing(undefined)}>Cancel</Button>
            <Button disabled={busy}>{editing.id ? "Rename" : "Create"}</Button>
          </form> : <Button size="sm" variant="outline" onClick={() => setEditing({ id: "", name: "" })}>
            <Plus /> Add pool
          </Button>}
          {!pools.length && <p className="mt-2 text-xs text-muted-foreground">
            Connecting your first account creates a default pool automatically.
          </p>}
        </div>
      </SettingsGroup>
    </AdvancedSettings>
  )
}
