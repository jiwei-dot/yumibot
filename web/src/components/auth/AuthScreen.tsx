import { useEffect, useLayoutEffect, useState, type FormEvent } from "react"
import { ArrowRight, Orbit } from "lucide-react"
import { api } from "@/api/client"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { reportError } from "@/lib/utils"

export function AuthScreen({ onSuccess }: { onSuccess: () => Promise<void> }) {
  const [inviteCode, setInviteCode] = useState(() => new URLSearchParams(window.location.search).get("invite")?.trim() || "")
  const [register, setRegister] = useState(!!inviteCode)
  const [initialized, setInitialized] = useState(true)
  const [busy, setBusy] = useState(false)

  useLayoutEffect(() => {
    if (new URLSearchParams(window.location.search).has("invite")) {
      window.history.replaceState(null, "", window.location.pathname)
    }
  }, [])

  useEffect(() => {
    let live = true
    api.authStatus().then(status => {
      if (live && status.initialized === false) {
        setInitialized(false)
        setRegister(true)
      }
    }).catch(() => { /* Keep requiring an invite if setup status is unavailable. */ })
    return () => { live = false }
  }, [])

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = new FormData(event.currentTarget)
    const email = String(form.get("email")).trim()
    const password = String(form.get("password"))
    setBusy(true)
    try {
      if (register) {
        await api.register({
          email, password, username: String(form.get("username")).trim(),
          invite_code: initialized ? inviteCode.trim() : undefined,
        })
      } else await api.login({ email, password })
      await onSuccess()
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  return (
    <main className="grid min-h-dvh place-items-center bg-muted p-5">
      <section className="w-full max-w-sm rounded-3xl border bg-background px-7 py-9 shadow-sm sm:p-9">
        <div className="mb-8 flex items-center gap-2 font-semibold"><Orbit className="text-brand" />YumiBot</div>
        <h1 className="mb-2 text-2xl font-semibold tracking-tight">{register ? "Create an account" : "Welcome back"}</h1>
        <p className="mb-7 text-sm text-muted-foreground">
          {!register ? "Sign in to your cloud computer." : initialized
            ? "Set up your personal cloud computer." : "Create the first administrator account."}
        </p>
        <form onSubmit={submit} className="space-y-5 text-sm font-medium">
          {register && <label className="grid gap-2">Username<Input name="username" autoComplete="username" required /></label>}
          <label className="grid gap-2">Email<Input name="email" type="email" autoComplete="email" required /></label>
          <label className="grid gap-2">Password
            <Input type="password" name="password" autoComplete={register ? "new-password" : "current-password"}
              minLength={register ? 8 : undefined} maxLength={register ? 72 : undefined}
              placeholder={register ? "At least 8 characters" : undefined} required />
          </label>
          {register && initialized && <label className="grid gap-2">Invite code
            <Input name="invite_code" autoComplete="off" value={inviteCode} onChange={e => setInviteCode(e.target.value)}
              placeholder="ym-..." required pattern=".*\S.*" />
          </label>}
          <Button className="h-10 w-full rounded-lg" disabled={busy}>
            {register ? "Create account" : "Sign in"} <ArrowRight />
          </Button>
        </form>
        <p className="mt-6 text-center text-sm text-muted-foreground">
          {register ? "Already have an account?" : "New to YumiBot?"}{" "}
          <button className="font-medium text-foreground hover:underline" disabled={busy} onClick={() => setRegister(!register)}>
            {register ? "Sign in" : "Create account"}
          </button>
        </p>
      </section>
    </main>
  )
}
