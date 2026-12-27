import assert from "node:assert/strict"
import test from "node:test"
import { fileURLToPath } from "node:url"
import { JSDOM } from "jsdom"
import { act, createElement } from "react"
import { runnerImport } from "vite"
import { admin, oauthCompletion } from "../src/api/client.ts"

function mockRequests(t, responses) {
  const sent = []
  t.mock.method(globalThis, "fetch", async (url, { method, body }) => {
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
  for (const operation of [admin.startOAuth, admin.completeOAuth, admin.saveAccount]) {
    await assert.rejects(operation({}), error => !error.message.includes("sensitive"))
  }
})

test("each permission PUT preserves the other switches and the saved model list", async t => {
  const policy = { allow_model_selection: true, show_execution_details: false, allow_multi_agent: true }
  const settings = { policy, allowed_models: ["manual"] }
  const sent = mockRequests(t, [settings])
  const current = await admin.policy()
  for (const key of Object.keys(policy)) {
    const next = { ...current, policy: { ...current.policy, [key]: !current.policy[key] } }
    await admin.savePolicy(next)
    assert.deepEqual(sent.at(-1), ["PUT", "/api/admin/policy", {
      policy: { ...policy, [key]: !policy[key] }, allowed_models: ["manual"],
    }])
  }
})

test("OAuth shows projected diagnostics and suppresses unrecognized errors", async t => {
  let error = { code: "network_unreachable", message: "Gateway could not reach the provider's sign-in server. If this machine needs a proxy, configure Outbound proxy in System & Network." }
  t.mock.method(globalThis, "fetch", async () => Response.json({ error }, { status: 400 }))
  await assert.rejects(admin.completeOAuth({}), e => e.message === error.message)
  error = { code: "missing_client_secret", message: "This provider's OAuth client requires a Client Secret. Add it under Advanced or use an API key." }
  await assert.rejects(admin.startOAuth({}), e => e.message === error.message)
  await assert.rejects(admin.saveAccount({}), e => e.message !== error.message)
  error = { code: "unknown", message: "sensitive" }
  await assert.rejects(admin.completeOAuth({}), e => !e.message.includes("sensitive"))
})

test("inline provider connections", async t => {
  const { window } = new JSDOM("<div id='root'></div>", { pretendToBeVisual: true })
  const globals = ["window", "document", "DocumentFragment", "HTMLElement", "HTMLSelectElement", "MutationObserver", "Node",
    "Event", "CustomEvent", "FormData", "getComputedStyle", "requestAnimationFrame", "cancelAnimationFrame"]
  for (const key of globals) {
    const previous = Object.getOwnPropertyDescriptor(globalThis, key)
    Object.defineProperty(globalThis, key, { configurable: true, writable: true, value: window[key] })
    t.after(() => previous ? Object.defineProperty(globalThis, key, previous) : delete globalThis[key])
  }
  globalThis.IS_REACT_ACT_ENVIRONMENT = true
  t.after(() => { window.close(); delete globalThis.IS_REACT_ACT_ENVIRONMENT })
  const { createRoot } = await import("react-dom/client")
  const root = fileURLToPath(new URL("../", import.meta.url))
  const { module: { ProviderHub } } = await runnerImport(root + "src/components/admin/ProviderHub.tsx", {
    root, resolve: { alias: { "@": root + "src" } },
  })
  const container = document.getElementById("root")
  const button = name => [...container.querySelectorAll("button")].find(b => b.textContent.startsWith(name))
  const click = name => act(async () => button(name).click())
  const tick = (t, ms) => act(async () => t.mock.timers.tick(ms))

  async function mount(t, ...responses) {
    const sent = mockRequests(t, [{ pools: [] }, { accounts: [] }, null, ...responses])
    const app = createRoot(container)
    t.after(async () => { await act(async () => app.unmount()) })
    await act(async () => app.render(createElement(ProviderHub)))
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
      const pool = sent[2][2]
      assert.equal(pool.name, "Default")
      assert.deepEqual(sent[2], ["POST", "/api/admin/pools", pool])
      assert.deepEqual(sent[3], ["POST", "/api/admin/oauth/start", { pool_id: pool.id, engine_family: engine, mode: "device" }])
      assert.equal(container.querySelector("code").textContent, device.user_code)
      assert.equal(container.querySelector("a").href, device.verification_uri)
      await tick(t, 2999)
      assert.equal(sent.length, 4)
      await tick(t, 1)
      assert.match(container.textContent, /Waiting for browser confirmation/)
      assert.equal(container.querySelector("[role=alert]"), null)
      await tick(t, 6999)
      assert.equal(sent.length, 5)
      await tick(t, 1)
      const poll = ["POST", "/api/admin/oauth/complete", { flow_id: "flow" }]
      assert.deepEqual(sent.slice(4, 6), [poll, poll])
      assert.ok(button("Test"))
      await tick(t, 30000)
      assert.equal(sent.length, 8)
    })
  }

  for (const [engine, mode, label] of [["claude", "pkce", "Sign in with Claude"], ["antigravity", "code", "Sign in with Google"]]) {
    await t.test(engine + " accepts a hosted code or a full callback URL", async t => {
      const flow = { mode, flow_id: "flow", callback_kind: "code", state: "original", authorize_url: "https://example.org/login" }
      const invalid = Response.json({ error: { code: "callback_invalid", message: "Check the code." } }, { status: 400 })
      const sent = await mount(t, flow, invalid, { status: "healthy", account_id: "saved" }, { pools: [] }, { accounts: [] })
      if (engine === "antigravity") await click("Antigravity")
      await click(label)
      assert.deepEqual(sent[3], ["POST", "/api/admin/oauth/start", { pool_id: sent[2][2].id, engine_family: engine, mode }])
      assert.doesNotMatch(container.textContent, /ERR_CONNECTION_REFUSED|Client ID|Client Secret/)
      assert.equal(container.querySelector("a").href, flow.authorize_url)
      const field = container.querySelector('input[placeholder="Paste the code shown after signing in"]')
      field.value = "  fixture-code#state "
      await click("Connect")
      assert.deepEqual(sent[4], ["POST", "/api/admin/oauth/complete",
        { flow_id: "flow", code: "fixture-code#state", state: "original" }])
      assert.equal(container.querySelector("[role=alert]").textContent, "Check the code.")
      const callback_url = "https://example.org/callback?state=returned&code=a%2Bb"
      field.value = callback_url
      await click("Connect")
      assert.deepEqual(sent[5], ["POST", "/api/admin/oauth/complete", { flow_id: "flow", callback_url }])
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
    assert.equal(sent.length, 4)
    await click("Continue with ChatGPT")
    await click("Grok")
    await tick(t, 10000)
    assert.equal(sent.length, 5)
    await click("Sign in with Grok")
    await tick(t, 3000)
    assert.equal(container.querySelector("[role=alert]").textContent, error.message)
    assert.doesNotMatch(container.textContent, /Waiting for browser/)
    await tick(t, 30000)
    assert.equal(sent.length, 7)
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
    assert.equal(sent.length, 5)
    await act(async () => button("API Key").dispatchEvent(new window.MouseEvent("mousedown", { bubbles: true })))
    assert.equal(signal.aborted, true)
    await act(async () => response.resolve(Response.json({ status: "healthy", account_id: "late" })))
    await tick(t, 30000)
    assert.equal(sent.length, 5)
    assert.ok(button("Save key"))
  })

  await t.test("Gemini saves an API key with the collapsed reserve and suppresses unsafe responses", async t => {
    const sent = await mount(t, Response.json({ error: { message: "sensitive" } }, { status: 400 }))
    await click("Gemini API")
    assert.equal(container.querySelectorAll("input[type=password]").length, 1)
    assert.equal(button("Advanced").getAttribute("aria-expanded"), "false")
    container.querySelector("input[type=password]").value = "test-key"
    await click("Save key")
    assert.equal(sent[3][2].metadata.reserve_micros, 500000)
    assert.equal(sent[3][2].credential.api_key, "test-key")
    assert.equal(sent[3][2].engine_family, "gemini")
    assert.doesNotMatch(container.querySelector("[role=alert]").textContent, /sensitive|test-key/)
  })
})
