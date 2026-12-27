import { useRef, useState } from "react"
import { Ellipsis, Pencil, Plug, Trash2 } from "lucide-react"
import { toast } from "sonner"
import { admin } from "@/api/client"
import type { Account, AccountTest } from "@/api/types"
import { SettingsGroup, SettingsRow } from "@/components/settings/SettingsLayout"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { reportError } from "@/lib/utils"
import { AccountForm } from "./AccountForm"
import type { ConnectionProps } from "@/components/providers/providers"
import { ProviderModelsSection, type ModelSettings } from "./ProviderModelsSection"
import { ProviderAuthCard } from "./ProviderAuthCard"
import { providerIcons } from "@/components/providers/ProviderIcons"

function AccountRow({ account, refresh, ...connection }: ConnectionProps & { account: Account; refresh: () => void }) {
  const [result, setResult] = useState<AccountTest>()
  const [busy, setBusy] = useState(false)
  const [dialog, setDialog] = useState<"edit" | "delete">()
  const trigger = useRef<HTMLButtonElement>(null)
  const kind = account.auth_kind === "api_key" ? "API key" : "Subscription"
  const label = account.metadata?.label?.trim()
  const status = account.status === "healthy" ? "Connected" : account.status === "disabled" ? "Disabled" : "Needs attention"

  async function test() {
    setBusy(true)
    setResult(undefined)
    try {
      setResult(await admin.testAccount(account.id))
    } catch {
      setResult({ ok: false, message: "", latency_ms: 0, status_code: 0 })
    } finally {
      setBusy(false)
    }
  }

  async function remove() {
    setBusy(true)
    try {
      await admin.remove("accounts", account.id)
      setDialog(undefined)
      refresh()
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  const verdict = result?.ok ? `Connected · ${result.latency_ms} ms` : "Needs attention"
  return (
    <>
      <SettingsRow title={label || kind} description={<span role="status">
        {label && kind + " · "}{busy && !dialog ? "Testing…" : result && account.status !== "disabled" ? verdict : status}
      </span>} control={
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button ref={trigger} variant="ghost" size="icon-sm" aria-label="Account actions" disabled={busy}>
              <Ellipsis />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end" onCloseAutoFocus={event => { if (dialog) event.preventDefault() }}>
            <DropdownMenuItem onSelect={test}><Plug />Test connection</DropdownMenuItem>
            <DropdownMenuItem onSelect={() => setDialog("edit")}><Pencil />Edit account</DropdownMenuItem>
            <DropdownMenuSeparator />
            <DropdownMenuItem variant="destructive" onSelect={() => setDialog("delete")}><Trash2 />Delete account</DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      } />
      {dialog && <Dialog open onOpenChange={open => { if (!open && !busy) setDialog(undefined) }}>
        <DialogContent className="max-h-[90dvh] overflow-y-auto bg-card p-5 text-sm"
          onCloseAutoFocus={event => { event.preventDefault(); trigger.current?.focus() }}>
          {dialog === "edit" ? <>
            <DialogHeader>
              <DialogTitle>Edit {connection.provider.name} account</DialogTitle>
              <DialogDescription>Leave credentials blank to keep them unchanged.</DialogDescription>
            </DialogHeader>
            <AccountForm account={account} {...connection} close={() => setDialog(undefined)}
              saved={() => { setDialog(undefined); setResult(undefined); connection.saved() }} />
          </> : <>
            <DialogHeader>
              <DialogTitle>Delete this account?</DialogTitle>
              <DialogDescription>This permanently removes the account from YumiBot.</DialogDescription>
            </DialogHeader>
            <DialogFooter>
              <Button variant="outline" disabled={busy} onClick={() => setDialog(undefined)}>Cancel</Button>
              <Button variant="destructive" disabled={busy} onClick={remove}>Delete</Button>
            </DialogFooter>
          </>}
        </DialogContent>
      </Dialog>}
    </>
  )
}

interface Props extends Omit<ConnectionProps, "saved">, ModelSettings {
  accounts: Account[]
  refresh: () => void
}

export function ProviderDetail({ provider, accounts, pools, ensurePool, refresh, allowSelection, reload }: Props) {
  const [session, setSession] = useState(0)
  const [accountRevision, setAccountRevision] = useState(0)
  const Icon = providerIcons[provider.engine]
  const rows = accounts.filter(account => account.engine_family === provider.engine)
  const connection = { provider, pools, ensurePool }

  function accountsChanged() {
    setAccountRevision(current => current + 1)
    refresh()
  }

  function saved(adding: boolean) {
    if (adding) setSession(current => current + 1)
    toast.success(adding ? "Account connected" : "Account updated")
    accountsChanged()
  }

  return (
    <div className="min-w-0 px-4 py-5 sm:px-6">
      <header className="flex items-center gap-2.5">
        <span className="grid size-8 place-items-center"><Icon className="size-6" /></span>
        <h3 className="text-base font-semibold">{provider.name}</h3>
      </header>
      <ProviderAuthCard key={session} {...connection} saved={() => saved(true)} />
      <h4 className="mt-2 border-t border-border/50 pt-4 text-xs font-medium text-muted-foreground/80">Connected accounts</h4>
      <SettingsGroup variant="flat" className="-mx-3 sm:-mx-4">
        {rows.length ? rows.map(account => (
          <AccountRow key={account.id} account={account} {...connection} refresh={accountsChanged} saved={() => saved(false)} />
        )) : <p className="px-3 py-3 text-xs leading-[18px] text-muted-foreground sm:px-4">No accounts connected yet.</p>}
      </SettingsGroup>
      <ProviderModelsSection accountRevision={accountRevision} engine={provider.engine} allowSelection={allowSelection} reload={reload} />
    </div>
  )
}
