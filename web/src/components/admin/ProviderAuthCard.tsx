import { useContext, useEffect, useEffectEvent, useRef, useState, type FormEvent } from "react"
import { admin, oauthCompletion, pollDevice } from "@/api/client"
import type { OAuthStartResult } from "@/api/types"
import { SearchDestination } from "@/components/settings/SettingsLayout"
import { Button } from "@/components/ui/button"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { AccountForm } from "./AccountForm"
import { OAuthStep } from "./OAuthStep"
import type { ConnectionProps } from "./providers"

function Subscription({ provider, ensurePool, saved }: ConnectionProps) {
  const [flow, setFlow] = useState<OAuthStartResult>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const request = useRef<AbortController | null>(null)
  const connected = useEffectEvent(saved)

  useEffect(() => () => request.current?.abort(), [])
  useEffect(() => {
    if (flow?.mode !== "device") return
    return pollDevice(flow, () => connected(), message => {
      setFlow(undefined)
      setError(message)
    })
  }, [flow])

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const controller = new AbortController()
    request.current = controller
    const { signal } = controller
    setError("")
    setBusy(true)
    try {
      if (!flow) {
        const pool_id = await ensurePool()
        if (signal.aborted) return
        const next = await admin.startOAuth({ pool_id, engine_family: provider.engine, mode: provider.login?.mode }, signal)
        if (signal.aborted) return
        const device = next?.mode === "device"
        const page = device ? next.verification_uri : next?.authorize_url
        if (!next?.flow_id || !page || !/^https:\/\//i.test(page) || (device && !next.user_code)) {
          throw new Error("Couldn’t open the provider’s sign-in page. Please try again.")
        }
        setFlow(next)
        return
      }
      const input = String(new FormData(event.currentTarget).get("callback") ?? "")
      const result = await admin.completeOAuth(oauthCompletion(flow, input), signal)
      if (signal.aborted) return
      if (result.status === "pending") {
        setError("Finish signing in with your provider, then try again.")
        return
      }
      saved()
    } catch (error) {
      if (!signal.aborted) setError(error instanceof Error ? error.message : "Couldn’t sign in.")
    } finally {
      if (!signal.aborted) setBusy(false)
    }
  }

  function cancel() {
    request.current?.abort()
    setFlow(undefined)
    setBusy(false)
    setError("")
  }

  return (
    <form onSubmit={submit} className="grid gap-3">
      {flow ? <OAuthStep flow={flow} busy={busy} cancel={cancel} />
        : <Button type="submit" className="max-w-full justify-self-start whitespace-normal" disabled={busy}>
          {busy ? "Starting sign-in…" : provider.login?.label}
        </Button>}
      {busy && !flow && <Button type="button" variant="ghost" className="justify-self-start" onClick={cancel}>Cancel</Button>}
      {error && <p role="alert" className="text-destructive wrap-anywhere">{error}</p>}
    </form>
  )
}

export function ProviderAuthCard(props: ConnectionProps) {
  const { login, apiUrl, engine } = props.provider
  const destination = useContext(SearchDestination)
  const [method, setMethod] = useState("subscription")
  useEffect(() => {
    if (destination.target?.startsWith(engine + ":")) setMethod("api")
    else if (destination.target === engine) setMethod("subscription")
  }, [destination, engine])
  return (
    <div className="min-w-0 py-4">
      {login && apiUrl ? (
        <Tabs value={method} onValueChange={setMethod} className="gap-4">
          <TabsList aria-label="Account type" className="group-data-[orientation=horizontal]/tabs:h-8">
            <TabsTrigger value="subscription">Subscription</TabsTrigger>
            <TabsTrigger value="api">API key</TabsTrigger>
          </TabsList>
          <TabsContent value="subscription"><Subscription {...props} /></TabsContent>
          <TabsContent value="api"><AccountForm {...props} /></TabsContent>
        </Tabs>
      ) : login ? <Subscription {...props} /> : <AccountForm {...props} />}
    </div>
  )
}
