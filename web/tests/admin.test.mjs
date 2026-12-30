import assert from "node:assert/strict"
import test from "node:test"
import { act, createElement } from "react"
import { mounted } from "./mounted.mjs"
import { admin, oauthCompletion } from "../src/api/client.ts"

function mockRequests(t, responses) {
  const sent = []
  t.mock.method(globalThis, "fetch", async (url, { method, body }) => {
    // Account and routing fixtures have their own request sequences.
    const catalog = url.match(/^\/api\/admin\/providers\/(\w+)\/models(?:\?refresh=1)?$/)
    if (catalog && method === "GET") return Response.json({ engine: catalog[1], name: catalog[1], revision: 1, models: [] })
    sent.push([method, url, body && JSON.parse(body)])
    const response = responses.shift()
    if (response instanceof Response || response instanceof Promise) return response
    return response ? Response.json(response) : new Response(null, { status: 204 })
  })
  return sent
}

test("settings read flat DTOs and write only operator-owned fields", async t => {
  const quota = { daily_api_micros: 20e6, root_turn_api_micros: 5e6, requests_per_minute: 60 }
  const network = { outbound_proxy: "", allowed_hosts: ["api.example.com"] }
  const runtime = { skills_dir: "", memory_mb: 2048, cpus: 1.25, idle_pause_minutes: 5,
    idle_stop_minutes: 20, auto_engine_order: ["grok", "codex"] }
  const sent = mockRequests(t, [quota, null, { ...network, default_hosts: ["api.x.ai"] }, null, runtime, null])
  await admin.saveDefaultQuota(await admin.defaultQuota())
  await admin.saveNetwork(await admin.network())
  await admin.saveRuntime(await admin.runtime())
  await admin.quota("a+b", quota)
  assert.deepEqual(sent, [
    ["GET", "/api/admin/quotas/default", undefined], ["PUT", "/api/admin/quotas/default", quota],
    ["GET", "/api/admin/network", undefined], ["PUT", "/api/admin/network", network],
    ["GET", "/api/admin/runtime", undefined], ["PUT", "/api/admin/runtime", runtime],
    ["PUT", "/api/admin/quotas/a%2Bb", quota],
  ])
})

test("OAuth passes the untouched callback URL, binds raw codes to state, and omits codes for devices", async t => {
  const request = { pool_id: "pool", engine_family: "codex", mode: "pkce" }
  const flow = { flow_id: "id", mode: "pkce", state: "original" }
  const callback_url = "http://localhost:1455/auth/callback?state=returned&code=a%2Bb"
  const account = { account_id: "account", engine_family: "codex", status: "healthy" }
  const sent = mockRequests(t, [flow, account])
  const started = await admin.startOAuth(request)
  assert.deepEqual(await admin.completeOAuth(oauthCompletion(started, callback_url)), account)
  assert.deepEqual(sent, [
    ["POST", "/api/admin/oauth/start", request],
    ["POST", "/api/admin/oauth/complete", { flow_id: "id", callback_url }],
  ])
  assert.deepEqual(oauthCompletion(flow, " raw "), { flow_id: "id", code: "raw", state: "original" })
  assert.deepEqual(oauthCompletion({ ...flow, mode: "device" }, "ignored"), { flow_id: "id" })
})

test("account probes use a bodyless POST and return the gateway verdict", async t => {
  const verdict = { ok: false, status_code: 403, latency_ms: 142, message: "Forbidden" }
  const sent = mockRequests(t, [verdict])
  assert.deepEqual(await admin.testAccount("a+b"), verdict)
  assert.deepEqual(sent, [["POST", "/api/admin/accounts/a%2Bb/test", undefined]])
})

test("credential-bearing endpoints never echo rejected payloads in errors", async t => {
  t.mock.method(globalThis, "fetch", async () => Response.json({ error: { message: "sensitive" } }, { status: 400 }))
  for (const operation of [admin.startOAuth, admin.completeOAuth, admin.saveAccount, admin.saveRealtime, admin.testRealtime]) {
    await assert.rejects(operation({}), error => !error.message.includes("sensitive"))
  }
})

test("each permission PUT preserves other switches and sends only policy", async t => {
  const policy = { allow_model_selection: true, show_execution_details: false, allow_multi_agent: true }
  const settings = { policy, allowed_models: ["manual"] }
  const sent = mockRequests(t, [settings])
  const current = await admin.policy()
  for (const key of Object.keys(policy)) {
    const next = { ...current, policy: { ...current.policy, [key]: !current.policy[key] } }
    await admin.savePolicy(next)
    assert.deepEqual(sent.at(-1), ["PUT", "/api/admin/policy", {
      policy: { ...policy, [key]: !policy[key] },
    }])
  }
})

test("OAuth shows projected diagnostics and suppresses unrecognized errors", async t => {
  let error = { code: "network_unreachable", message: "Gateway could not reach the provider's sign-in server. If this machine needs a proxy, configure Outbound proxy in System & Network." }
  t.mock.method(globalThis, "fetch", async () => Response.json({ error }, { status: 400 }))
  await assert.rejects(admin.completeOAuth({}), e => e.message === error.message.replace("System & Network", "Settings → Network"))
  error = { code: "missing_client_secret", message: "This provider's OAuth client requires a Client Secret. Add it under Advanced or use an API key." }
  await assert.rejects(admin.startOAuth({}), e => e.message === error.message)
  await assert.rejects(admin.saveAccount({}), e => e.message !== error.message)
  error = { code: "unknown", message: "sensitive" }
  await assert.rejects(admin.completeOAuth({}), e => !e.message.includes("sensitive"))
})

test("mounted settings", async t => {
  const { dom, window, createRoot, server, input, find, byName, action, press, key } = await mounted(t)
  const { ProviderHub } = await server.ssrLoadModule("/src/components/admin/ProviderHub.tsx")
  const { default: AdminSettings } = await server.ssrLoadModule("/src/components/admin/AdminSettings.tsx")
  const { ThemeProvider } = await server.ssrLoadModule("/src/components/layout/Theme.tsx")
  const container = document.getElementById("root")
  const button = name => [...container.querySelectorAll("button")].find(b => b.textContent.startsWith(name))
  const click = name => act(async () => button(name).click())
  const tick = (t, ms) => act(async () => t.mock.timers.tick(ms))

  const runtime = { memory_mb: 2048, cpus: 2, idle_pause_minutes: 10, idle_stop_minutes: 30,
    skills_dir: "/shared", auto_engine_order: ["claude", "codex", "grok", "antigravity"] }

  async function mount(t, ...responses) {
    const sent = mockRequests(t, [{ pools: [] }, { accounts: [] }, runtime, null, ...responses])
    const app = createRoot(container)
    t.after(async () => { await act(async () => app.unmount()) })
    await act(async () => app.render(createElement(ProviderHub, { allowSelection: true, reload: async () => {} })))
    return sent
  }

  const device = { flow_id: "flow", mode: "device", verification_uri: "https://example.org/device",
    user_code: "ABCD-1234", interval_seconds: 1 }
  for (const [engine, name, label] of [
    ["codex", "Codex", "Continue with ChatGPT"], ["grok", "Grok", "Sign in with Grok"],
  ]) {
    await t.test(name + " polls pending HTTP 202 at the updated interval, then stops", async t => {
      const pending = Response.json({ status: "pending", interval_seconds: 7 }, { status: 202 })
      const account = { id: "connected", status: "healthy", engine_family: engine, auth_kind: "oauth_subscription" }
      const sent = await mount(t, device, pending, { ...account, account_id: account.id }, { pools: [] }, { accounts: [account] })
      t.mock.timers.enable({ apis: ["setTimeout"] })
      await click(name)
      await click(label)
      const pool = sent[3][2]
      assert.equal(pool.name, "Default")
      assert.deepEqual(sent[3], ["POST", "/api/admin/pools", pool])
      assert.deepEqual(sent[4], ["POST", "/api/admin/oauth/start", { pool_id: pool.id, engine_family: engine, mode: "device" }])
      assert.equal(container.querySelector("code").textContent, device.user_code)
      assert.equal(container.querySelector("a").href, device.verification_uri)
      await tick(t, 2999)
      assert.equal(sent.length, 5)
      await tick(t, 1)
      assert.match(container.textContent, /Waiting for browser confirmation/)
      assert.equal(container.querySelector("[role=alert]"), null)
      await tick(t, 6999)
      assert.equal(sent.length, 6)
      await tick(t, 1)
      const poll = ["POST", "/api/admin/oauth/complete", { flow_id: "flow" }]
      assert.deepEqual(sent.slice(5, 7), [poll, poll])
      assert.ok(container.querySelector('[aria-label="Account actions"]'))
      assert.doesNotMatch(container.textContent, /Priority |Default|OAuth|PKCE/)
      assert.ok(button(label))
      assert.ok(container.textContent.includes(`Auto currently routes to ${name}`))
      await tick(t, 30000)
      assert.equal(sent.length, 9)
      assert.ok(fetch.mock.calls.some(call => call.arguments[0] === `/api/admin/providers/${engine}/models?refresh=1`))
    })
  }

  for (const [engine, mode, label] of [["claude", "pkce", "Sign in with Claude"], ["antigravity", "code", "Sign in with Google"]]) {
    await t.test(engine + " accepts a hosted code or a full callback URL", async t => {
      const flow = { mode, flow_id: "flow", callback_kind: "code", state: "original", authorize_url: "https://example.org/login" }
      const invalid = Response.json({ error: { code: "callback_invalid", message: "Check the code." } }, { status: 400 })
      const sent = await mount(t, flow, invalid, { status: "healthy", account_id: "saved" }, { pools: [] }, { accounts: [] })
      if (engine === "antigravity") await click("Antigravity")
      await click(label)
      assert.deepEqual(sent[4], ["POST", "/api/admin/oauth/start", { pool_id: sent[3][2].id, engine_family: engine, mode }])
      assert.doesNotMatch(container.textContent, /ERR_CONNECTION_REFUSED|Client ID|Client Secret/)
      assert.equal(container.querySelector("a").href, flow.authorize_url)
      const field = container.querySelector('input[placeholder="Paste the code shown after signing in"]')
      field.value = "  fixture-code#state "
      await click("Connect")
      assert.deepEqual(sent[5], ["POST", "/api/admin/oauth/complete",
        { flow_id: "flow", code: "fixture-code#state", state: "original" }])
      assert.equal(container.querySelector("[role=alert]").textContent, "Check the code.")
      const callback_url = "https://example.org/callback?state=returned&code=a%2Bb"
      field.value = callback_url
      await click("Connect")
      assert.deepEqual(sent[6], ["POST", "/api/admin/oauth/complete", { flow_id: "flow", callback_url }])
    })
  }

  await t.test("device polling stops on cancellation, provider change and terminal errors", async t => {
    const error = { code: "rate_limited", message: "Wait a moment and try again." }
    const sent = await mount(t, device, device, device, Response.json({ error }, { status: 429 }))
    t.mock.timers.enable({ apis: ["setTimeout"] })
    await click("Codex")
    await click("Continue with ChatGPT")
    await click("Cancel")
    await tick(t, 10000)
    assert.equal(sent.length, 5)
    await click("Continue with ChatGPT")
    await click("Grok")
    await tick(t, 10000)
    assert.equal(sent.length, 6)
    await click("Sign in with Grok")
    await tick(t, 3000)
    assert.equal(container.querySelector("[role=alert]").textContent, error.message)
    assert.doesNotMatch(container.textContent, /Waiting for browser/)
    await tick(t, 30000)
    assert.equal(sent.length, 8)
  })

  await t.test("switching to API Key aborts an in-flight device request and ignores its late result", async t => {
    const response = Promise.withResolvers()
    const sent = await mount(t, device, response.promise)
    t.mock.timers.enable({ apis: ["setTimeout"] })
    await click("Codex")
    await click("Continue with ChatGPT")
    await tick(t, 3000)
    const { signal } = fetch.mock.calls.at(-1).arguments[1]
    assert.equal(signal.aborted, false)
    await tick(t, 30000)
    assert.equal(sent.length, 6)
    await act(async () => button("API key").dispatchEvent(new window.MouseEvent("mousedown", { bubbles: true })))
    assert.equal(signal.aborted, true)
    await act(async () => response.resolve(Response.json({ status: "healthy", account_id: "late" })))
    await tick(t, 30000)
    assert.equal(sent.length, 6)
    assert.ok(button("Save key"))
  })

  await t.test("Antigravity offers Google sign-in and saves a Gemini key with the collapsed reserve", async t => {
    const sent = await mount(t, Response.json({ error: { message: "sensitive" } }, { status: 400 }))
    await click("Antigravity")
    assert.deepEqual([...container.querySelectorAll("[role=tab]")].map(tab => tab.textContent), ["Subscription", "API key"])
    assert.ok(button("Sign in with Google"))
    await act(async () => button("API key").dispatchEvent(new window.MouseEvent("mousedown", { bubbles: true })))
    assert.equal(container.querySelectorAll("input[type=password]").length, 1)
    assert.equal(button("Advanced").getAttribute("aria-expanded"), "false")
    assert.ok(button("Save key").disabled)
    await input(container.querySelector("input[type=password]"), "test-key")
    await click("Save key")
    const [method, url, account] = sent.at(-1)
    assert.deepEqual([method, url], ["POST", "/api/admin/accounts"])
    assert.equal(account.metadata.reserve_micros, 500000)
    assert.equal(account.credential.api_key, "test-key")
    assert.equal(account.engine_family, "antigravity")
    assert.equal(account.auth_kind, "api_key")
    assert.equal(account.base_url, "https://generativelanguage.googleapis.com")
    assert.doesNotMatch(container.querySelector("[role=alert]").textContent, /sensitive|test-key/)
  })
  await t.test("Antigravity projects its unavailable diagnostic", async t => {
    const error = { code: "antigravity_unavailable", message: "Antigravity CLI is not configured on this gateway host." }
    await mount(t, Response.json({ error }, { status: 400 }))
    await click("Antigravity")
    await click("Sign in with Google")
    assert.equal(container.querySelector("[role=alert]").textContent, error.message)
  })

  await t.test("DeepSeek saves an API key with its default base URL", async t => {
    const account = { id: "key", engine_family: "dsh", auth_kind: "api_key", status: "healthy" }
    const sent = await mount(t, null, { pools: [] }, { accounts: [account] })
    await click("DeepSeek")
    await act(async () => button("API key").dispatchEvent(new window.MouseEvent("mousedown", { bubbles: true })))
    await input(find('input[name="secret"]'), "test-key")
    await click("Save key")
    const [method, url, saved] = sent[4]
    assert.deepEqual([method, url], ["POST", "/api/admin/accounts"])
    assert.equal(saved.engine_family, "dsh")
    assert.equal(saved.auth_kind, "api_key")
    assert.equal(saved.base_url, "https://api.deepseek.com")
    assert.deepEqual(saved.credential, { api_key: "test-key" })
    assert.ok(byName("Account actions"))
  })

  const search = async query => {
    await key(document.activeElement, "/")
    const field = byName("Search settings")
    assert.equal(document.activeElement, field)
    await input(field, query)
    await key(field, "Enter")
  }
  const quota = { daily_api_micros: 20e6, root_turn_api_micros: 5e6, requests_per_minute: 60 }
  const network = { outbound_proxy: "", allowed_hosts: [], default_hosts: ["api.example.com"] }

  async function shell(t, ...responses) {
    const sent = mockRequests(t, responses)
    const app = createRoot(container)
    const close = t.mock.fn()
    const reload = t.mock.fn(async () => {})
    t.after(async () => { await act(async () => app.unmount()) })
    await act(async () => app.render(createElement(ThemeProvider, null, createElement(AdminSettings, { user: { id: "me", role: "admin" }, close, reload, allowSelection: false }))))
    return { sent, close, reload }
  }

  await t.test("Settings lists five providers and connects DeepSeek by PKCE with the full loopback URL", async t => {
    const flow = { flow_id: "flow", mode: "pkce", callback_kind: "url", authorize_url: "https://example.org/login" }
    const account = { id: "connected", engine_family: "dsh", auth_kind: "oauth_subscription", status: "healthy" }
    const pools = [{ id: "p", name: "Default" }]
    const { sent } = await shell(t, { pools }, { accounts: [] }, runtime, flow,
      { account_id: account.id, engine_family: "dsh", status: "healthy" }, { pools }, { accounts: [account] })
    await press(byName("Providers"))
    const nav = find('nav[aria-label="Providers"]')
    const choices = nav.querySelectorAll("button")
    const names = ["Claude Code", "Codex", "Grok", "Antigravity", "DeepSeek"]
    assert.equal(choices.length, names.length)
    for (const [index, name] of names.entries()) {
      assert.ok(choices[index].textContent.startsWith(name))
      assert.ok(choices[index].querySelector('svg[fill="currentColor"] path'))
    }
    assert.doesNotMatch(nav.textContent, /Gemini API/)
    assert.match(choices[4].textContent, /DeepSeek Harness/)
    await press(choices[4])
    await press(action("Sign in with DeepSeek"))
    assert.deepEqual(sent[3], ["POST", "/api/admin/oauth/start", { pool_id: "p", engine_family: "dsh", mode: "pkce" }])
    assert.equal(find('a[target="_blank"]').href, flow.authorize_url)
    const callback_url = "http://127.0.0.1:1455/auth/callback?state=returned&code=a%2Bb"
    await input(byName("Paste the redirect URL after signing in"), callback_url)
    await press(action("Connect"))
    assert.deepEqual(sent[4], ["POST", "/api/admin/oauth/complete", { flow_id: "flow", callback_url }])
    assert.match(choices[4].textContent, /1 connected/)
    assert.ok(fetch.mock.calls.some(call => call.arguments[0] === "/api/admin/providers/dsh/models?refresh=1"))
  })

  await t.test("DeepSeek uses loopback auto-callback on local host and completes via BroadcastChannel", async t => {
    const channels = new Map()
    class FakeBroadcastChannel {
      constructor(name) {
        this.name = name
        this.listeners = new Set()
        if (!channels.has(name)) channels.set(name, new Set())
        channels.get(name).add(this)
      }
      addEventListener(type, fn) { if (type === "message") this.listeners.add(fn) }
      postMessage(data) {
        for (const peer of channels.get(this.name) ?? []) {
          if (peer !== this) peer.listeners.forEach(fn => fn({ data }))
        }
      }
      close() { channels.get(this.name)?.delete(this) }
    }
    const prevBC = globalThis.BroadcastChannel
    globalThis.BroadcastChannel = FakeBroadcastChannel
    dom.reconfigure({ url: "http://127.0.0.1:8090/" })
    t.after(() => {
      globalThis.BroadcastChannel = prevBC
      dom.reconfigure({ url: "https://example.org" })
    })
    const pools = [{ id: "p", name: "Default" }]
    const flow = { flow_id: "dsh-auto", mode: "pkce", callback_kind: "url", state: "expected-state", authorize_url: "https://platform.deepseek.com/dsh/authorize?authorize_id=ok" }
    const account = { id: "connected", engine_family: "dsh", auth_kind: "oauth_subscription", status: "healthy" }
    const { sent } = await shell(t, { pools }, { accounts: [] }, runtime, flow,
      { account_id: account.id, engine_family: "dsh", status: "healthy" }, { pools }, { accounts: [account] })
    await press(byName("Providers"))
    const choices = [...find('nav[aria-label="Providers"]').querySelectorAll("button")]
    await press(choices[4])
    await press(action("Sign in with DeepSeek"))
    assert.deepEqual(sent[3], ["POST", "/api/admin/oauth/start", {
      pool_id: "p", engine_family: "dsh", mode: "pkce", redirect_uri: "http://127.0.0.1:8090/oauth/callback",
    }])
    const sender = new FakeBroadcastChannel("yumibot-oauth-callback")
    const acks = []
    sender.addEventListener("message", ev => acks.push(ev.data))
    const wrong = "http://127.0.0.1:8090/oauth/callback?code=c&state=other-state"
    await act(async () => { sender.postMessage({ type: "oauth-callback", callback_url: wrong, state: "other-state" }) })
    assert.equal(acks.length, 0)
    assert.equal(sent.length, 4)
    const callback_url = "http://127.0.0.1:8090/oauth/callback?code=auth-code&state=expected-state"
    await act(async () => { sender.postMessage({ type: "oauth-callback", callback_url, state: "expected-state" }) })
    sender.close()
    assert.deepEqual(acks, [{ type: "oauth-callback-ack", state: "expected-state" }])
    assert.deepEqual(sent[4], ["POST", "/api/admin/oauth/complete", { flow_id: "dsh-auto", callback_url }])
  })

  await t.test("General theme persists and Escape dismisses nested layers before Settings", async t => {
    const { close, sent } = await shell(t)
    assert.match(find('[data-slot="settings-header"]').textContent, /General/)
    assert.match(find("#theme").textContent, /System/)
    await key(find("#theme"), "Enter")
    assert.ok(find("[role=listbox]"))
    await key(document.activeElement, "Escape")
    assert.equal(close.mock.callCount(), 0)
    assert.equal(find("[role=listbox]"), null)
    await key(find("#theme"), "Enter")
    const dark = [...document.querySelectorAll("[role=option]")].find(option => option.textContent === "Dark")
    await key(dark, "Enter")
    assert.equal(localStorage.getItem("yumibot.theme"), "dark")
    assert.ok(document.documentElement.classList.contains("dark"))
    await key(find("#theme"), "/", { isComposing: true })
    assert.notEqual(document.activeElement, byName("Search settings"))
    await key(find("#theme"), "/")
    await input(byName("Search settings"), "theme")
    await key(document.activeElement, "Escape")
    assert.equal(byName("Search settings").value, "")
    assert.equal(close.mock.callCount(), 0)
    await key(document.activeElement, "Escape")
    assert.equal(close.mock.callCount(), 1)
    assert.equal(sent.length, 0)
  })

  await t.test("search focuses rows after async load and expands advanced settings", async t => {
    const { sent } = await shell(t, network, runtime, { invites: [] }, quota, { users: [] }, { pools: [] }, { accounts: [] }, runtime)
    for (const [term, label] of [["proxy", "Outbound proxy"], ["skills", "Skills folder"], ["budget", "Daily API budget"], ["pools", "Account pools"]]) {
      await search(term)
      assert.ok(document.activeElement.textContent.includes(label), label)
      assert.equal(action("Apply changes"), undefined)
      assert.equal(byName("Search settings").value, "")
    }
    assert.ok(action("Add pool"))
    await search("base URL")
    assert.equal(action("Advanced").getAttribute("aria-expanded"), "true")
    assert.ok(document.activeElement.querySelector('input[name="priority"]'))
    await search("Gemini API key")
    assert.equal(document.activeElement, find('input[name="secret"]'))
    assert.ok(action("Save key").disabled)
    assert.ok(sent.every(([method]) => method === "GET"))
  })

  await t.test("Gemini and routing searches navigate to the matching Providers controls", async t => {
    const inventory = [{ pools: [] }, { accounts: [] }, runtime]
    await shell(t, ...inventory, ...inventory)
    await search("gemini")
    assert.equal(byName("Providers").getAttribute("aria-current"), "page")
    assert.match(document.activeElement.textContent, /^Antigravity/)
    assert.ok(action("Sign in with Google"))
    await press(byName("General"))
    for (const term of ["default", "auto", "order", "routing", "fallback", "priority"]) {
      await search(term)
      assert.equal(byName("Providers").getAttribute("aria-current"), "page")
      assert.equal(document.activeElement.querySelector("h2").textContent, "Auto routing")
    }
    assert.match(document.activeElement.textContent, /Connect at least one provider above to enable Auto routing/)
  })

  const orderRows = () => [...byName("Auto provider order").querySelectorAll("li")]
  const routing = () => byName("Auto provider order").closest("section").textContent

  await t.test("Providers skips unhealthy accounts and saves only the reordered engines", async t => {
    const accounts = [
      { id: "a", engine_family: "claude", status: "unhealthy" },
      { id: "b", engine_family: "claude", status: "disabled" },
      { id: "c", engine_family: "codex", status: "healthy" },
    ]
    const { sent } = await shell(t, { pools: [] }, { accounts }, runtime)
    await press(byName("Providers"))
    assert.equal(action("Account pools").getAttribute("aria-expanded"), "false")
    assert.match(routing(), /Auto currently routes to Codex/)
    assert.deepEqual(orderRows().map(row => row.textContent), ["1Claude Code", "2Codex", "3Grok", "4Antigravity", "5DeepSeek"])
    assert.deepEqual(orderRows().map(row => row.querySelector('[role="img"]').getAttribute("aria-label")),
      ["Not connected", "Connected", "Not connected", "Not connected", "Not connected"])
    assert.ok(byName("Move Claude Code up").disabled)
    assert.ok(byName("Move DeepSeek down").disabled)
    assert.equal(action("Apply changes"), undefined)
    assert.equal(action("Reset"), undefined)
    await press(byName("Move Claude Code down"))
    assert.equal(orderRows()[0].textContent, "1Codex")
    await press(action("Reset"))
    assert.equal(orderRows()[0].textContent, "1Claude Code")
    assert.equal(action("Apply changes"), undefined)
    assert.ok(sent.every(([method]) => method === "GET"))
    await press(byName("Move Codex up"))
    await press(byName("Move Antigravity up"))
    await press(action("Apply changes"))
    assert.deepEqual(sent.at(-1), ["PUT", "/api/admin/runtime", {
      ...runtime, auto_engine_order: ["codex", "claude", "antigravity", "grok", "dsh"],
    }])
    assert.equal(action("Apply changes"), undefined)
    assert.equal(action("Reset"), undefined)
  })

  await t.test("a saved four-engine order appends DeepSeek for editing and routes to it only after save", async t => {
    const accounts = [{ id: "a", engine_family: "dsh", status: "healthy" }]
    const legacy = { ...runtime, auto_engine_order: ["grok", "claude", "antigravity", "codex"] }
    const { sent } = await shell(t, { pools: [] }, { accounts }, legacy)
    await press(byName("Providers"))
    assert.deepEqual(orderRows().map(row => row.textContent), ["1Grok", "2Claude Code", "3Antigravity", "4Codex", "5DeepSeek"])
    assert.match(routing(), /No connected provider is in the saved order/)
    assert.equal(action("Apply changes"), undefined)
    await press(byName("Move DeepSeek up"))
    assert.match(routing(), /No connected provider is in the saved order/)
    assert.ok(sent.every(([method]) => method === "GET"))
    await press(action("Apply changes"))
    assert.deepEqual(sent.at(-1), ["PUT", "/api/admin/runtime", {
      ...legacy, auto_engine_order: ["grok", "claude", "antigravity", "dsh", "codex"],
    }])
    assert.match(routing(), /Auto currently routes to DeepSeek/)
  })

  await t.test("legacy Gemini entries merge and the active route changes only after a successful save", async t => {
    const accounts = [
      { id: "a", engine_family: "gemini", status: "healthy", auth_kind: "api_key" },
      { id: "b", engine_family: "codex", status: "healthy" },
    ]
    const legacy = { ...runtime, auto_engine_order: ["gemini", "codex", "antigravity"] }
    const { sent } = await shell(t, { pools: [] }, { accounts }, legacy, Response.json({}, { status: 400 }))
    await press(byName("Providers"))
    assert.deepEqual(orderRows().map(row => row.textContent), ["1Antigravity", "2Codex", "3Claude Code", "4Grok", "5DeepSeek"])
    assert.match(routing(), /Auto currently routes to Antigravity/)
    await press(byName("Move Codex up"))
    assert.match(routing(), /Auto currently routes to Antigravity/)
    await press(action("Apply changes"))
    assert.match(find('[data-slot="settings-page"]').textContent, /Not saved/)
    assert.match(routing(), /Auto currently routes to Antigravity/)
    await press(action("Apply changes"))
    assert.deepEqual(sent.at(-1), ["PUT", "/api/admin/runtime", {
      ...runtime, auto_engine_order: ["codex", "antigravity", "claude", "grok", "dsh"],
    }])
    assert.match(routing(), /Auto currently routes to Codex/)
  })

  await t.test("Runtime edits cloud limits and collapsed skills without changing the saved order", async t => {
    const custom = { ...runtime, auto_engine_order: ["grok", "codex"] }
    const { sent } = await shell(t, custom)
    await press(byName("Runtime"))
    assert.equal(byName("Auto provider order"), null)
    assert.equal(action("Apply changes"), undefined)
    assert.equal(action("Advanced").getAttribute("aria-expanded"), "false")
    await input(find("#memory"), "4")
    await press(action("Advanced"))
    await input(find("#skills"), "/skills")
    await press(action("Advanced"))
    await press(action("Apply changes"))
    assert.deepEqual(sent.at(-1), ["PUT", "/api/admin/runtime", { ...custom, memory_mb: 4096, skills_dir: "/skills" }])
    assert.equal(action("Apply changes"), undefined)
  })

  await t.test("Invite codes search, creation, one-time sharing and revocation in Users & quotas", async t => {
    const writeText = t.mock.fn(async () => {})
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } })
    t.after(() => { delete navigator.clipboard })
    const code = "ym-test+secret"
    const invite = { id: "abc+", label: "Team", code_prefix: "ym-test", max_uses: 5, used_count: 0,
      active: true, created_at: "2026-01-01T00:00:00Z", expires_at: "2026-01-08T00:00:00Z" }
    const revoked = { ...invite, active: false, revoked_at: "2026-01-02T00:00:00Z" }
    const { sent } = await shell(t, { invites: [] }, quota, { users: [] },
      Response.json({ invite, code }, { status: 201 }), { invites: [invite] }, null, { invites: [revoked] })
    await search("Invite codes")
    assert.equal(byName("Users & quotas").getAttribute("aria-current"), "page")
    const section = document.activeElement
    assert.equal(section.querySelector("h2").textContent, "Invite codes")
    assert.match(section.textContent, /No invite codes yet\./)
    await input(byName("Invite label"), " Team ")
    for (const [name, value] of [["Max uses", "5 uses"], ["Expiration", "7 days"]]) {
      await key(byName(name), "Enter")
      const option = [...document.querySelectorAll('[role="option"]')].find(item => item.textContent === value)
      await key(option, "Enter")
    }
    await press(action("Create invite"))
    assert.deepEqual(sent.slice(-2), [
      ["POST", "/api/admin/invites", { label: "Team", max_uses: 5, expires_hours: 168 }],
      ["GET", "/api/admin/invites", undefined],
    ])
    assert.equal(section.querySelector("code").textContent, code)
    const row = section.querySelector('[data-slot="settings-row"]')
    assert.match(row.textContent, /Team.*ym-test….*0 \/ 5 used.*Expires.*Active/)
    assert.ok(!row.textContent.includes(code))
    await press(action("Copy code"))
    await press(action("Copy link"))
    assert.deepEqual(writeText.mock.calls.map(call => call.arguments[0]), [code, "https://example.org/?invite=ym-test%2Bsecret"])
    await press(action("Dismiss"))
    assert.ok(!document.body.textContent.includes(code))
    assert.equal(action("Copy code"), undefined)
    await press(action("Revoke"))
    assert.deepEqual(sent.slice(-2), [
      ["DELETE", "/api/admin/invites/abc%2B", undefined], ["GET", "/api/admin/invites", undefined],
    ])
    assert.match(section.textContent, /Revoked/)
    assert.equal(action("Revoke"), undefined)
  })

  await t.test("quota inheritance distinguishes explicit zero, missing flag and reset without writes on expand", async t => {
    const zero = { daily_api_micros: 0, root_turn_api_micros: 0, requests_per_minute: 0 }
    const users = [
      { id: "a", username: "Ann", quota: zero, has_quota_override: false },
      { id: "b+", username: "Ben", quota: zero, has_quota_override: true },
      { id: "c", username: "Cal", quota: zero },
    ]
    const { sent } = await shell(t, { invites: [] }, quota, { users })
    await press(byName("Users & quotas"))
    const row = name => [...document.querySelectorAll("button")].find(b => b.textContent.startsWith(name))
    assert.match(row("Ann").textContent, /Uses default limits/)
    assert.match(row("Ben").textContent, /RPM Blocked/)
    assert.match(row("Cal").textContent, /Default or zero limits/)
    assert.equal(action("Apply changes"), undefined)
    await press(row("Cal"))
    assert.equal(action("Reset to defaults"), undefined)
    await press(row("Cal"))
    await input(find("input[name=daily]"), "12")
    await press(action("Reset"))
    assert.equal(find("input[name=daily]").value, "20")
    await press(row("Ann"))
    assert.equal(document.querySelectorAll("input[name=daily]")[1].value, "20")
    assert.equal(action("Apply personal limits"), undefined)
    assert.equal(action("Reset to defaults"), undefined)
    await press(row("Ben"))
    assert.equal(sent.length, 3)
    await press(action("Reset to defaults"))
    assert.deepEqual(sent.at(-1), ["DELETE", "/api/admin/quotas/b%2B", undefined])
    assert.match(row("Ben").textContent, /Uses default limits/)
    await input(document.querySelectorAll("input[name=daily]")[1], "7")
    await press(action("Apply personal limits"))
    assert.deepEqual(sent.at(-1), ["PUT", "/api/admin/quotas/a", { ...quota, preset: "custom", daily_api_micros: 7e6 }])
    assert.equal(action("Apply personal limits"), undefined)
  })

  await t.test("Live voice saves only changed credentials and probes the saved configuration", async t => {
    const config = {
      enabled: false, provider: "qwen-omni-realtime", model: "qwen3.8-omni-flash-realtime",
      endpoint_url: "wss://dashscope.aliyuncs.com/api-ws/v1/realtime", voice: "Tina", allow_invited: true,
      idle_timeout_seconds: 60, image_min_interval_ms: 3000, daily_budget_micros: 5e6,
      vad_threshold: 0.5, silence_duration_ms: 600,
    }
    const initial = { ...config, api_key_configured: true, api_key_hint: "••••abcd" }
    const changed = { ...config, enabled: true, daily_budget_micros: 1250000 }
    const { sent } = await shell(t, initial, { ...initial, ...changed }, { ok: true, latency_ms: 142 },
      { ok: false, error: "Connection failed." }, { ...changed, api_key_configured: false },
      { ...changed, api_key_configured: true, api_key_hint: "••••wxyz" })
    await press(byName("Live voice"))
    assert.deepEqual(sent[0], ["GET", "/api/admin/realtime", undefined])
    assert.equal(find("#model").value, config.model)
    const key = find("#realtime-key")
    assert.equal(key.type, "password")
    assert.equal(key.value, "")
    assert.equal(key.placeholder, "Configured (••••abcd)")
    assert.equal(action("Apply changes"), undefined)
    await press(find("#enabled"))
    assert.equal(action("Test connection").disabled, true)
    await search("silence guardrails")
    assert.equal(action("Cost & silence guardrails").getAttribute("aria-expanded"), "true")
    const budget = find("#daily_budget_micros")
    const budgetRow = budget.closest('[data-slot="settings-row"]')
    assert.match(budgetRow.textContent, /Global UTC daily cap in USD\. Use 0 to pause sessions or -1 for unlimited\./)
    assert.doesNotMatch(budgetRow.textContent, /not yet enforced/)
    assert.equal(budget.value, "5")
    await input(budget, "1.25")
    await press(action("Apply changes"))
    assert.deepEqual(sent.at(-1), ["PUT", "/api/admin/realtime", changed])
    assert.equal(action("Apply changes"), undefined)
    await press(action("Test connection"))
    assert.deepEqual(sent.at(-1), ["POST", "/api/admin/realtime/test", undefined])
    assert.match(document.body.textContent, /Connected in 142 ms/)
    await press(action("Test connection"))
    assert.match(document.body.textContent, /Connection failed/)
    await press(action("Clear key"))
    await press(action("Undo"))
    assert.equal(action("Apply changes"), undefined)
    await press(action("Clear key"))
    await press(action("Apply changes"))
    assert.deepEqual(sent.at(-1), ["PUT", "/api/admin/realtime", { ...changed, api_key: "" }])
    assert.equal(action("Test connection").disabled, true)
    await input(key, "new-key-wxyz")
    await press(action("Apply changes"))
    assert.equal(sent.at(-1)[2].api_key, "new-key-wxyz")
    assert.equal(key.value, "")
    assert.equal(key.placeholder, "Configured (••••wxyz)")
  })

  await t.test("network submits normalized domains without built-ins and only when changed", async t => {
    const { sent } = await shell(t, network)
    await press(byName("Network"))
    assert.equal(action("Apply changes"), undefined)
    await search("default domains")
    assert.match(document.activeElement.textContent, /api.example.com/)
    await input(find("#hosts"), "one.example, one.example\ntwo.example")
    await press(action("Apply changes"))
    assert.deepEqual(sent.at(-1), ["PUT", "/api/admin/network", {
      outbound_proxy: "", allowed_hosts: ["one.example", "two.example"],
    }])
    assert.equal(action("Apply changes"), undefined)
  })

  await t.test("usage retains totals while refreshing and paginates in place", async t => {
    const totals = { cost_micros: 15e6, input_tokens: 2, output_tokens: 3 }
    const attempts = Array.from({ length: 51 }, (_, id) => ({ id, engine: "claude", status: "ok", ...totals }))
    const next = Promise.withResolvers()
    await shell(t, { usage: { ...totals, attempts: attempts.slice(0, 50), next_cursor: "next" } },
      { usage: { ...totals, attempts: attempts.slice(50) } }, next.promise, Response.json({}, { status: 503 }))
    await press(byName("Usage"))
    assert.equal(document.querySelectorAll("tbody tr").length, 50)
    assert.match(find("tbody").textContent, /Claude Code/)
    await press(action("Load more"))
    assert.equal(document.querySelectorAll("tbody tr").length, 51)
    await press(byName("Refresh usage"))
    assert.match(find('[data-slot="settings-page"]').textContent, /\$15/)
    assert.ok(byName("Refresh usage").disabled)
    await act(async () => next.resolve(Response.json({ usage: { ...totals, cost_micros: 20e6 } })))
    assert.match(find('[data-slot="settings-page"]').textContent, /\$20/)
    await press(byName("Refresh usage"))
    assert.match(find('[data-slot="settings-page"]').textContent, /\$20/)
    assert.equal(byName("Refresh usage").disabled, false)
  })

  await t.test("Access contains only three switches and rolls back failed optimistic changes", async t => {
    const policy = { allow_model_selection: false, show_execution_details: false, allow_multi_agent: true }
    const pending = Promise.withResolvers()
    const { sent, reload } = await shell(t, { policy, allowed_models: ["existing"] }, pending.promise)
    await press(byName("Access"))
    assert.equal(find("#allowed-models"), null)
    await press(find("#allow_model_selection"))
    assert.equal(document.querySelectorAll('[role="switch"]').length, 3)
    assert.equal(find("textarea"), null)
    assert.equal(find("#allow_model_selection").getAttribute("aria-checked"), "true")
    assert.ok(find("#allow_model_selection").disabled)
    assert.match(find('[data-slot="settings-page"]').textContent, /Saving…/)
    await act(async () => pending.resolve(Response.json({}, { status: 400 })))
    assert.equal(find("#allowed-models"), null)
    assert.equal(reload.mock.callCount(), 0)
    assert.match(find('[data-slot="settings-page"]').textContent, /Not saved/)
    await press(find("#allow_model_selection"))
    assert.equal(action("Save models"), undefined)
    assert.equal(find("textarea"), null)
    assert.equal(reload.mock.callCount(), 1)
    assert.deepEqual(sent.at(-1), ["PUT", "/api/admin/policy", {
      policy: { ...policy, allow_model_selection: true },
    }])
  })

  await t.test("models searches open Providers and Escape cancels inline creation", async t => {
    const { close } = await shell(t, { pools: [] }, { accounts: [] }, runtime)
    for (const term of ["models", "custom model"]) {
      await search(term)
      assert.equal(byName("Providers").getAttribute("aria-current"), "page")
      assert.equal(document.activeElement, byName("Models"))
    }
    assert.match(byName("Models").textContent, /Model selection is currently off in Access/)
    await press(action("Add custom model"))
    await key(byName("Model ID"), "Escape")
    assert.equal(byName("Model ID"), null)
    assert.equal(close.mock.callCount(), 0)
  })

  const { ProviderModelsSection } = await server.ssrLoadModule("/src/components/admin/ProviderModelsSection.tsx")
  const modelsPath = "/api/admin/providers/codex/models"
  const catalog = { engine: "codex", name: "Codex", revision: 7, available: false, models: [
    { id: "gpt-new", name: "New model", fast_mode: true },
    { id: "gpt-old", name: "Old model", legacy: true },
    { id: "test", name: "Custom model", custom: true },
  ] }
  const custom = [{ id: "test", name: "Custom model" }]
  const checked = name => byName(name).getAttribute("aria-checked") === "true"

  async function modelEditor(t, ...responses) {
    let current = catalog
    const sent = []
    const reload = t.mock.fn(async () => {})
    t.mock.method(globalThis, "fetch", async (url, { method, body }) => {
      const data = body && JSON.parse(body)
      sent.push([method, url, data])
      if (method === "GET") return Response.json(current)
      const response = await responses.shift()
      if (response instanceof Response) return response
      if (response?.conflict) {
        current = response.conflict
        return Response.json({}, { status: 409 })
      }
      const models = [
        ...current.models.filter(row => !row.custom),
        ...data.custom_models.map(row => ({ ...row, name: row.name ?? row.id, custom: true })),
      ].map(row => ({ ...row, hidden: data.hidden_models.includes(row.id) }))
      current = { ...current, models: models.reverse(), revision: current.revision + 1 }
      return Response.json(current)
    })
    const app = createRoot(container)
    t.after(async () => { await act(async () => app.unmount()) })
    await act(async () => app.render(createElement(ProviderModelsSection, { engine: "codex", reload, allowSelection: false })))
    assert.deepEqual(sent, [["GET", modelsPath, undefined]])
    return { sent, reload }
  }

  await t.test("model filters match names and IDs, bulk edits preserve other rows and stable order", async t => {
    const { sent, reload } = await modelEditor(t)
    const filter = byName("Filter models")
    const order = () => [...container.querySelectorAll("[role=switch]")].map(row => row.getAttribute("aria-label"))
    const names = ["New model", "Old model", "Custom model"]
    assert.deepEqual(order(), names)
    assert.match(container.textContent, /Fast mode.*Legacy.*Custom/)
    await input(filter, "GPT-")
    assert.deepEqual(order(), names.slice(0, 2))
    await press(action("Hide matches"))
    assert.deepEqual(sent.at(-1), ["PUT", modelsPath, {
      revision: 7, hidden_models: ["gpt-new", "gpt-old"], custom_models: custom,
    }])
    assert.match(container.textContent, /3 models · 2 hidden/)
    await input(filter, "Old model")
    assert.deepEqual(order(), ["Old model"])
    await press(action("Show matches"))
    assert.deepEqual(sent.at(-1)[2].hidden_models, ["gpt-new"])
    await input(filter, "")
    assert.deepEqual(order(), names)
    await press(action("Hide all"))
    assert.deepEqual(sent.at(-1)[2].hidden_models, ["gpt-new", "gpt-old", "test"])
    await press(action("Show all"))
    assert.deepEqual(sent.at(-1)[2].hidden_models, [])
    assert.equal(reload.mock.callCount(), 4)
  })

  await t.test("rapid switches are optimistic, serialize revisions and roll back only failed writes", async t => {
    const first = Promise.withResolvers()
    const second = Promise.withResolvers()
    const { sent, reload } = await modelEditor(t, first.promise, second.promise)
    await press(byName("New model"))
    await press(byName("Old model"))
    assert.ok(!checked("New model") && !checked("Old model"))
    assert.equal(sent.length, 2)
    assert.deepEqual(sent[1][2], { revision: 7, hidden_models: ["gpt-new"], custom_models: custom })
    await act(async () => first.resolve())
    assert.deepEqual(sent[2][2], { revision: 8, hidden_models: ["gpt-new", "gpt-old"], custom_models: custom })
    assert.ok(!checked("New model") && !checked("Old model"))
    await act(async () => second.resolve(Response.json({ error: { message: "Save failed" } }, { status: 500 })))
    assert.ok(!checked("New model") && checked("Old model"))
    assert.equal(find("[role=alert]").textContent, "Save failed")
    assert.equal(reload.mock.callCount(), 1)
  })

  await t.test("stale revisions refetch the server catalog before another save", async t => {
    const { sent } = await modelEditor(t, { conflict: {
      ...catalog, revision: 15, models: [{ id: "remote", name: "Remote model" }],
    } })
    await press(byName("New model"))
    assert.deepEqual(sent.at(-1), ["GET", modelsPath, undefined])
    assert.equal(byName("New model"), null)
    assert.ok(checked("Remote model"))
    assert.match(find("[role=alert]").textContent, /changed elsewhere/)
    await press(byName("Remote model"))
    assert.deepEqual(sent.at(-1)[2], { revision: 15, hidden_models: ["remote"], custom_models: [] })
    assert.equal(find("[role=alert]"), null)
  })

  await t.test("custom models validate IDs inline, submit on Enter and delete without metadata", async t => {
    const { sent, reload } = await modelEditor(t)
    await press(action("Add custom model"))
    const id = byName("Model ID")
    for (const invalid of ["bad id", "codex:bad", "-bad", "a".repeat(129)]) {
      await input(id, invalid)
      await key(id, "Enter")
      assert.match(find("[role=alert]").textContent, /1–128 characters/)
    }
    await input(id, "gpt-new")
    await press(action("Add model"))
    assert.match(find("[role=alert]").textContent, /already exists/)
    assert.equal(sent.length, 1)
    await input(id, "  my-model  ")
    await input(byName("Display name"), "  Personal  ")
    await key(id, "Enter", { isComposing: true })
    assert.equal(sent.length, 1)
    await key(byName("Display name"), "Enter")
    assert.equal(byName("Model ID"), null)
    assert.deepEqual(sent.at(-1)[2], {
      revision: 7, hidden_models: [], custom_models: [...custom, { id: "my-model", name: "Personal" }],
    })
    assert.ok(checked("Personal"))
    await press(byName("Delete Personal"))
    assert.equal(byName("Personal"), null)
    assert.deepEqual(sent.at(-1)[2], { revision: 8, hidden_models: [], custom_models: custom })
    assert.equal(reload.mock.callCount(), 2)
    await press(action("Add custom model"))
    await input(byName("Model ID"), "vendor/custom")
    await key(byName("Model ID"), "Enter")
    assert.deepEqual(sent.at(-1)[2].custom_models, [...custom, { id: "vendor/custom" }])
  })

  await t.test("Antigravity validates provider-specific custom model syntax before saving", async t => {
    const { sent } = await shell(t, { pools: [] }, { accounts: [] }, runtime)
    await search("gemini")
    await press(action("Add custom model"))
    await input(byName("Model ID"), "vendor/custom")
    await press(action("Add model"))
    assert.match(find("[role=alert]").textContent, /Antigravity IDs/)
    assert.ok(sent.every(([method]) => method === "GET"))
  })

  await t.test("account menu probes inline and nested edit or delete can be dismissed independently", async t => {
    const account = { id: "12345678-secret", pool_id: "p", status: "healthy", priority: 0, engine_family: "claude",
      auth_kind: "oauth_subscription", metadata: { label: "Team" }, base_url: "https://example.org" }
    const { sent, close, reload } = await shell(t, { pools: [{ id: "p", name: "Default" }] }, { accounts: [account] }, runtime,
      { ok: true, latency_ms: 142 }, null, { pools: [] }, { accounts: [] })
    await press(byName("Providers"))
    const page = find('[data-slot="settings-page"]')
    assert.doesNotMatch(page.textContent, /12345678|Priority |Default|OAuth|PKCE/)
    assert.match(page.textContent, /Team/)
    const menu = async label => {
      await key(byName("Account actions"), "Enter")
      await press([...document.querySelectorAll("[role=menuitem]")].find(node => node.textContent === label))
    }
    await menu("Test connection")
    assert.match(page.textContent, /Connected · 142 ms/)
    await menu("Edit account")
    assert.equal(document.querySelectorAll('[role="dialog"]').length, 2)
    assert.ok(action("Save changes").disabled)
    const secret = find('input[name="secret"]')
    assert.equal(secret.type, "password")
    await input(secret, "temporary")
    assert.equal(action("Save changes").disabled, false)
    await input(secret, "")
    assert.equal(action("Save changes").disabled, true)
    await key(find("#account-status"), "Enter")
    const disabled = [...document.querySelectorAll("[role=option]")].find(option => option.textContent === "Disabled")
    await key(disabled, "Enter")
    assert.equal(action("Save changes").disabled, false)
    await key(secret, "Escape")
    assert.equal(document.querySelectorAll('[role="dialog"]').length, 1)
    assert.equal(close.mock.callCount(), 0)
    await menu("Delete account")
    assert.equal(sent.length, 4)
    await press(action("Delete"))
    assert.equal(reload.mock.callCount(), 1)
    assert.match(routing(), /Connect at least one provider/)
    assert.deepEqual(sent[4], ["DELETE", "/api/admin/accounts?id=12345678-secret", undefined])
    assert.equal(byName("Account actions"), null)
    assert.ok(fetch.mock.calls.some(call => call.arguments[0] === "/api/admin/providers/claude/models?refresh=1"))
  })

  await t.test("leaving Providers aborts an in-flight sign-in and ignores any late response", async t => {
    const pending = Promise.withResolvers()
    const { sent } = await shell(t, { pools: [{ id: "p" }] }, { accounts: [] }, runtime, pending.promise)
    await search("codex")
    await press(action("Continue with ChatGPT"))
    const { signal } = fetch.mock.calls.at(-1).arguments[1]
    assert.equal(signal.aborted, false)
    await press(byName("General"))
    assert.equal(signal.aborted, true)
    await act(async () => pending.resolve(Response.json(device)))
    assert.equal(sent.length, 4)
    assert.equal(find("code"), null)
  })

  await t.test("chat draft and keyboard focus survive Settings and the mobile sidebar closes before opening", async t => {
    const { AppShell } = await server.ssrLoadModule("/src/components/layout/AppShell.tsx")
    mockRequests(t, [{ threads: [] }])
    const app = createRoot(container)
    const config = { user: { role: "admin", username: "Admin" }, policy: {}, sandbox: { state: "paused" } }
    t.after(async () => { await act(async () => app.unmount()) })
    await act(async () => app.render(createElement(AppShell, { config })))
    const draft = byName("Message")
    await input(draft, "unfinished message")
    draft.focus()
    await key(draft, ",", { ctrlKey: true })
    assert.ok(byName("Close settings"))
    await key(document.activeElement, "Escape")
    assert.equal(document.activeElement, draft)
    assert.equal(byName("Message").value, "unfinished message")
    await press(byName("Toggle sidebar"))
    const gear = find('button[aria-label="Settings"]')
    assert.match(gear.title, /^Settings \((Ctrl\+|⌘),\)$/)
    await press(gear)
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 10)) })
    assert.equal(find('[data-slot="sheet-content"]'), null)
    assert.ok(byName("Close settings"))
    await press(byName("Close settings"))
    assert.equal(document.activeElement, byName("Toggle sidebar"))
    assert.equal(byName("Message").value, "unfinished message")
  })

  await t.test("members can open personal settings by keyboard and sidebar, with restricted search", async t => {
    const { AppShell } = await server.ssrLoadModule("/src/components/layout/AppShell.tsx")
    mockRequests(t, [{ threads: [] }])
    const app = createRoot(container)
    const config = { user: { role: "user", username: "Member" }, policy: {}, sandbox: { state: "paused" } }
    t.after(async () => { await act(async () => app.unmount()) })
    await act(async () => app.render(createElement(ThemeProvider, null, createElement(AppShell, { config }))))
    await key(byName("Message"), ",", { metaKey: true })
    assert.ok(byName("Usage & limits"))
    assert.ok(byName("General"))
    for (const label of ["Providers", "Live voice", "Users & quotas", "Usage", "Network", "Access", "Runtime"]) {
      assert.equal(byName(label), null)
    }
    await input(byName("Search settings"), "proxy")
    assert.match(document.body.textContent, /No settings found/)
    await press(byName("Close settings"))
    await press(byName("Toggle sidebar"))
    assert.ok(find('button[aria-label="Settings"]'))
    const before = localStorage.getItem("yumibot.theme")
    await press(find('button[aria-label^="Theme:"]'))
    assert.notEqual(localStorage.getItem("yumibot.theme"), before)
    await press(find('button[aria-label="Settings"]'))
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 10)) })
    assert.ok(byName("Usage & limits"))
    assert.equal(byName("Providers"), null)
    assert.ok(fetch.mock.calls.every(call => !call.arguments[0].startsWith("/api/admin")))
  })
})

test("mounted registration", async t => {
  const { window, createRoot, server, input, find, action, press } = await mounted(t)
  const { AuthScreen } = await server.ssrLoadModule("/src/components/auth/AuthScreen.tsx")
  const account = { username: "Ann", email: "ann@example.org", password: "test-password" }
  const inviteField = () => find("input[name=invite_code]")

  async function mount(t, status, url = "/") {
    window.history.replaceState(null, "", url)
    const sent = mockRequests(t, [status, null])
    const app = createRoot(find("#root"))
    t.after(async () => { await act(async () => app.unmount()) })
    await act(async () => app.render(createElement(AuthScreen, { onSuccess: async () => {} })))
    assert.deepEqual(sent, [["GET", "/api/auth/status", undefined]])
    return sent
  }

  async function fillAccount() {
    for (const [name, value] of Object.entries(account)) await input(find(`input[name=${name}]`), value)
  }

  await t.test("first administrator signs up without an invite code", async t => {
    const sent = await mount(t, { initialized: false })
    assert.match(document.body.textContent, /Create the first administrator account\./)
    assert.equal(inviteField(), null)
    await fillAccount()
    await press(action("Create account"))
    assert.deepEqual(sent[1], ["POST", "/api/auth/register", account])
  })

  await t.test("initialized deployments default to sign in and require an invite for registration", async t => {
    const sent = await mount(t, { initialized: true })
    assert.ok(action("Sign in"))
    assert.equal(inviteField(), null)
    await press(action("Create account"))
    await fillAccount()
    assert.ok(inviteField().required)
    await press(action("Create account"))
    assert.equal(sent.length, 1)
    await input(inviteField(), " ym-manual ")
    await press(action("Create account"))
    assert.deepEqual(sent[1], ["POST", "/api/auth/register", { ...account, invite_code: "ym-manual" }])
  })

  await t.test("invite links open registration and scrub the prefilled code from the URL", async t => {
    const sent = await mount(t, { initialized: true }, "/?invite=ym-test123")
    assert.equal(window.location.search, "")
    assert.equal(inviteField().value, "ym-test123")
    assert.equal(inviteField().autocomplete, "off")
    const pw = find("input[name=password]")
    assert.equal(pw.minLength, 8)
    assert.equal(pw.placeholder, "At least 8 characters")
    await fillAccount()
    await press(action("Create account"))
    assert.deepEqual(sent[1], ["POST", "/api/auth/register", { ...account, invite_code: "ym-test123" }])
  })

  await t.test("status failure keeps invite-only registration", async t => {
    await mount(t, new Response(null, { status: 503 }))
    await press(action("Create account"))
    assert.ok(inviteField().required)
  })
})
