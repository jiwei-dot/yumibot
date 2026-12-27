import { useState } from "react"
import { Pencil, Trash2 } from "lucide-react"
import { toast } from "sonner"
import { admin } from "@/api/client"
import type { Account, AccountTest, Pool } from "@/api/types"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Confirm } from "@/components/ui/confirm"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { AccountForm } from "./AccountForm"
import { AccountPools } from "./AccountPools"
import type { ConnectionProps } from "./providers"
import { ProviderAuthCard } from "./ProviderAuthCard"
import { providerIcons } from "./ProviderIcons"
import { SettingSection } from "./SettingSection"

function AccountRow({ account, pool, edit, refresh }: {
  account: Account
  pool?: Pool
  edit: () => void
  refresh: () => void
}) {
  const [result, setResult] = useState<AccountTest>()
  const [busy, setBusy] = useState(false)

  async function test() {
    setBusy(true)
    setResult(undefined)
    try {
      setResult(await admin.testAccount(account.id))
    } catch {
      setResult({ ok: false, message: "Test failed. Try again.", latency_ms: 0, status_code: 0 })
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="flex flex-wrap items-center gap-2 px-4 py-3 text-xs text-muted-foreground">
      <div className="min-w-0 flex-[1_1_9rem] space-y-1">
        <div className="flex flex-wrap items-center gap-2">
          <span className={account.status === "healthy" ? "size-1.5 rounded-full bg-foreground" : "size-1.5 rounded-full bg-muted-foreground/40"} />
          <Badge variant="secondary" className="rounded-md px-1.5 py-0 text-[11px]">
            {account.auth_kind === "api_key" ? "API" : "Subscription"}
          </Badge>
          <span className="capitalize">{account.status}</span>
        </div>
        <p className="wrap-anywhere">
          {pool?.name ?? account.pool_id} · <span className="font-mono">{account.id.slice(0, 8)}</span>
        </p>
      </div>
      <div className="ml-auto flex flex-wrap items-center justify-end gap-0.5">
        {result?.ok && <Badge role="status" variant="outline" className="mr-1 font-mono text-[11px]">
          OK · {result.latency_ms}ms
        </Badge>}
        <Button variant="ghost" size="xs" disabled={busy} onClick={test}>{busy ? "Testing…" : "Test"}</Button>
        <Button variant="ghost" size="xs" onClick={edit}><Pencil /> Edit</Button>
        <Confirm title="Delete this account?" description="This change is permanent." action="Delete"
          onConfirm={async () => { await admin.remove("accounts", account.id); refresh() }}>
          <Button variant="ghost" size="icon-xs" title="Delete" aria-label="Delete account" className="hover:text-destructive">
            <Trash2 />
          </Button>
        </Confirm>
      </div>
      {result && !result.ok && <Badge role="alert" variant="outline"
        className="max-w-full rounded-lg border-destructive/20 bg-destructive/5 whitespace-normal text-destructive wrap-anywhere">
        {result.status_code > 0 && `HTTP ${result.status_code} · `}{result.message || "Connection failed"}
      </Badge>}
    </div>
  )
}

interface Props extends Omit<ConnectionProps, "saved"> {
  accounts: Account[]
  refresh: () => void
}

export function ProviderDetail({ provider, accounts, pools, ensurePool, refresh }: Props) {
  const [editing, setEditing] = useState<Account>()
  const Icon = providerIcons[provider.engine]
  const rows = accounts.filter(account => account.engine_family === provider.engine)

  function saved() {
    toast.success(editing ? "Account updated" : "Account connected")
    refresh()
  }

  return (
    <div className="min-w-0 flex-1 space-y-5">
      <header className="flex items-center gap-2.5">
        <Icon className="size-6" />
        <h2 className="text-base font-semibold tracking-tight">{provider.name}</h2>
      </header>
      <ProviderAuthCard provider={provider} pools={pools} ensurePool={ensurePool} saved={saved} />
      <SettingSection title="Connected accounts">
        {rows.length ? rows.map(account => (
          <AccountRow key={account.id} account={account} pool={pools.find(p => p.id === account.pool_id)}
            edit={() => setEditing(account)} refresh={refresh} />
        )) : <p className="px-4 py-3 text-muted-foreground">No accounts connected yet.</p>}
      </SettingSection>
      <AccountPools pools={pools} accounts={accounts} refresh={refresh} />
      {editing && <Dialog open onOpenChange={open => { if (!open) setEditing(undefined) }}>
        <DialogContent className="max-h-[90dvh] overflow-y-auto bg-card p-5">
          <DialogHeader>
            <DialogTitle>Edit {provider.name} account</DialogTitle>
            <DialogDescription>Leave credentials blank to keep them unchanged.</DialogDescription>
          </DialogHeader>
          <AccountForm account={editing} provider={provider} pools={pools} ensurePool={ensurePool}
            saved={saved} close={() => setEditing(undefined)} />
        </DialogContent>
      </Dialog>}
    </div>
  )
}
