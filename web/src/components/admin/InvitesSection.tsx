import { useEffect, useState, type FormEvent } from "react"
import { Check, Copy, Link } from "lucide-react"
import { admin } from "@/api/client"
import type { CreatedInvite, Invite, QuotaPreset } from "@/api/types"
import { SettingsGroup, SettingsRow, SettingsSection } from "@/components/settings/SettingsLayout"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { presetLabels } from "@/lib/usage"
import { reportError } from "@/lib/utils"
import { useSettings } from "@/components/settings/useSettings"

function InviteCallout({ code, dismiss }: { code: string; dismiss: () => void }) {
  const [copied, setCopied] = useState<"code" | "link">()
  useEffect(() => {
    if (!copied) return
    const timer = window.setTimeout(() => setCopied(undefined), 2000)
    return () => window.clearTimeout(timer)
  }, [copied])

  async function copy(kind: "code" | "link") {
    try {
      const text = kind === "code" ? code : `${window.location.origin}/?invite=${encodeURIComponent(code)}`
      await navigator.clipboard.writeText(text)
      setCopied(kind)
    } catch {
      reportError(new Error("Couldn’t access the clipboard. Select and copy the code manually."))
    }
  }

  return (
    <div className="grid gap-2 rounded-xl border bg-muted/40 p-4">
      <p className="text-sm">Shown once. Share this code or link with the person you’re inviting.</p>
      <code className="font-mono text-base font-semibold wrap-anywhere select-all">{code}</code>
      <div className="flex flex-wrap gap-2">
        <Button size="sm" variant="outline" onClick={() => copy("code")}>
          {copied === "code" ? <Check /> : <Copy />} Copy code
        </Button>
        <Button size="sm" variant="outline" onClick={() => copy("link")}>
          {copied === "link" ? <Check /> : <Link />} Copy link
        </Button>
        <Button size="sm" variant="ghost" className="ml-auto" onClick={dismiss}>Dismiss</Button>
      </div>
    </div>
  )
}

function status(invite: Invite) {
  if (invite.revoked_at) return "Revoked"
  if (invite.active) return "Active"
  return invite.used_count >= invite.max_uses ? "Used" : "Expired"
}

export function InvitesSection() {
  const invites = useSettings(admin.invites)
  const [label, setLabel] = useState("")
  const [preset, setPreset] = useState<QuotaPreset>("invited")
  const [uses, setUses] = useState("1")
  const [hours, setHours] = useState("24")
  const [created, setCreated] = useState<CreatedInvite>()
  const [busy, setBusy] = useState(false)

  async function create(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    setBusy(true)
    try {
      const result = await admin.createInvite({
        quota_preset: preset, label: label.trim() || undefined, max_uses: Number(uses), expires_hours: Number(hours),
      })
      setCreated(result)
      setLabel("")
      invites.refresh()
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  async function revoke(id: string) {
    setBusy(true)
    try {
      await admin.revokeInvite(id)
      if (created?.invite.id === id) setCreated(undefined)
      invites.refresh()
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  return (
    <SettingsSection title="Invite codes" description="New accounts require an invite code after initial setup." target="invites">
      <div className="grid gap-3">
        <form className="flex flex-wrap gap-2" onSubmit={create}>
          <Input className="min-w-0 flex-[1_1_12rem]" placeholder="Label (optional)" aria-label="Invite label"
            value={label} onChange={e => setLabel(e.target.value)} disabled={busy} />
          <Select value={preset} onValueChange={value => setPreset(value as QuotaPreset)} disabled={busy}>
            <SelectTrigger aria-label="Quota preset"><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value="invited">Invited — $1/5h, $5/7d</SelectItem>
              <SelectItem value="trusted">Trusted — $5/5h, $25/7d</SelectItem>
            </SelectContent>
          </Select>
          <Select value={uses} onValueChange={setUses} disabled={busy}>
            <SelectTrigger aria-label="Max uses"><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value="1">1 use</SelectItem>
              <SelectItem value="5">5 uses</SelectItem>
              <SelectItem value="10">10 uses</SelectItem>
            </SelectContent>
          </Select>
          <Select value={hours} onValueChange={setHours} disabled={busy}>
            <SelectTrigger aria-label="Expiration"><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value="24">24 hours</SelectItem>
              <SelectItem value="168">7 days</SelectItem>
              <SelectItem value="720">30 days</SelectItem>
              <SelectItem value="0">Never</SelectItem>
            </SelectContent>
          </Select>
          <Button type="submit" disabled={busy}>Create invite</Button>
        </form>
        {created && <InviteCallout key={created.invite.id} code={created.code} dismiss={() => setCreated(undefined)} />}
        <SettingsGroup>
          {!invites.data ? invites.fallback : invites.data.length ? invites.data.map(invite => {
            const prefix = invite.code_prefix + "…"
            const details = [invite.label && prefix, `${invite.used_count} / ${invite.max_uses} used`]
            if (invite.active && invite.expires_at) details.push("Expires " + new Date(invite.expires_at).toLocaleString())
            return (
              <SettingsRow key={invite.id} title={invite.label || prefix} description={details.filter(Boolean).join(" · ")}
                control={<div className="flex items-center gap-2">
                  {invite.quota_preset && <Badge variant="outline">{presetLabels[invite.quota_preset]}</Badge>}
                  <Badge variant={invite.active ? "secondary" : "outline"}>{status(invite)}</Badge>
                  {invite.active && <Button variant="outline" size="sm" disabled={busy || invites.refreshing}
                    onClick={() => revoke(invite.id)}>Revoke</Button>}
                </div>} />
            )
          }) : <p className="p-4 text-sm text-muted-foreground">No invite codes yet.</p>}
        </SettingsGroup>
      </div>
    </SettingsSection>
  )
}
