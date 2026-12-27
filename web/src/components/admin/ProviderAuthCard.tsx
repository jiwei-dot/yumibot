import { useContext, useEffect, useEffectEvent, useRef, useState, type FormEvent } from "react"
import { admin, oauthCompletion, pollDevice } from "@/api/client"
import type { Engine, OAuthStart, OAuthStartResult } from "@/api/types"
import { SearchDestination } from "@/components/settings/SettingsLayout"
import { Button } from "@/components/ui/button"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { AccountForm } from "./AccountForm"
import { OAuthStep } from "./OAuthStep"
import type { ConnectionProps } from "@/components/providers/providers"

function loopbackCallback(engine: Engine) {
  if (engine !== "dsh" || typeof window === "undefined") return undefined
  const { protocol, hostname, port, origin } = window.location
  const loopback = hostname === "127.0.0.1" || hostname === "localhost" || hostname === "[::1]"
  return protocol === "http:" && loopback && port ? `${origin}/oauth/callback` : undefined
}

function Subscription({ provider, ensurePool, saved }: ConnectionProps) {
  const [flow, setFlow] = useState<OAuthStartResult>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState("")
  const request = useRef<AbortController | null>(null)
  const connected = useEffectEvent(saved)
  const autoCallback = Boolean(loopbackCallback(provider.engine))

  async function complete(current: OAuthStartResult, input: string) {
    request.current?.abort()
    const controller = new AbortController()
    request.current = controller
    const { signal } = controller
    setError("")
    setBusy(true)
    try {
      const result = await admin.completeOAuth(oauthCompletion(current, input), signal)
      if (signal.aborted) return
      if (result.status === "pending") {
        setError("Finish signing in with your provider, then try again.")
        return
      }
      connected()
    } catch (error) {
      if (!signal.aborted) setError(error instanceof Error ? error.message : "Couldn’t sign in.")
    } finally {
      if (!signal.aborted) setBusy(false)
    }
  }

  const receiveCallback = useEffectEvent((current: OAuthStartResult, callbackURL: string) => {
    void complete(current, callbackURL)
  })

  useEffect(() => () => request.current?.abort(), [])
  useEffect(() => {
    if (flow?.mode !== "device") return
    return pollDevice(flow, () => connected(), message => {
      setFlow(undefined)
      setError(message)
    })
  }, [flow])
  useEffect(() => {
    if (flow?.mode !== "pkce" || flow.callback_kind !== "url" || !flow.state || typeof BroadcastChannel === "undefined") return
    const channel = new BroadcastChannel("yumibot-oauth-callback")
    let handled = false
    channel.addEventListener("message", event => {
      const data = event.data as { type?: unknown; callback_url?: unknown } | null
      if (data?.type !== "oauth-callback" || typeof data.callback_url !== "string") return
      let state = ""
      try {
        state = new URL(data.callback_url).searchParams.get("state") ?? ""
      } catch {
        return
      }
      if (state !== flow.state) return
      channel.postMessage({ type: "oauth-callback-ack", state: flow.state })
      if (handled) return
      handled = true
      receiveCallback(flow, data.callback_url)
    })
    return () => channel.close()
  }, [flow])

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (flow) {
      const input = String(new FormData(event.currentTarget).get("callback") ?? "")
      await complete(flow, input)
      return
    }
    const controller = new AbortController()
    request.current = controller
    const { signal } = controller
    setError("")
    setBusy(true)
    try {
      const pool_id = await ensurePool()
      if (signal.aborted) return
      const redirect_uri = loopbackCallback(provider.engine)
      const payload: OAuthStart = { pool_id, engine_family: provider.engine, mode: provider.login.mode, ...(redirect_uri ? { redirect_uri } : {}) }
      const next = await admin.startOAuth(payload, signal)
      if (signal.aborted) return
      const device = next?.mode === "device"
      const page = device ? next.verification_uri : next?.authorize_url
      if (!next?.flow_id || !page || !/^https:\/\//i.test(page) || (device && !next.user_code)) {
        throw new Error("Couldn’t open the provider’s sign-in page. Please try again.")
      }
      setFlow(next)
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
      {flow ? <OAuthStep flow={flow} busy={busy} autoCallback={autoCallback} cancel={cancel} />
        : <Button type="submit" className="max-w-full justify-self-start whitespace-normal" disabled={busy}>
          {busy ? "Starting sign-in…" : provider.login.label}
        </Button>}
      {busy && !flow && <Button type="button" variant="ghost" className="justify-self-start" onClick={cancel}>Cancel</Button>}
      {error && <p role="alert" className="text-destructive wrap-anywhere">{error}</p>}
    </form>
  )
}

export function ProviderAuthCard(props: ConnectionProps) {
  const { engine } = props.provider
  const destination = useContext(SearchDestination)
  const [method, setMethod] = useState("subscription")
  useEffect(() => {
    if (destination.target?.startsWith(engine + ":")) setMethod("api")
    else if (destination.target === engine) setMethod("subscription")
  }, [destination, engine])
  return (
    <div className="min-w-0 py-4">
      <Tabs value={method} onValueChange={setMethod} className="gap-4">
        <TabsList aria-label="Account type" className="group-data-[orientation=horizontal]/tabs:h-8">
          <TabsTrigger value="subscription">Subscription</TabsTrigger>
          <TabsTrigger value="api">API key</TabsTrigger>
        </TabsList>
        <TabsContent value="subscription"><Subscription {...props} /></TabsContent>
        <TabsContent value="api"><AccountForm {...props} /></TabsContent>
      </Tabs>
    </div>
  )
}
