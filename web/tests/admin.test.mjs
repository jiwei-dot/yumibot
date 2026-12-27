import assert from "node:assert/strict"
import test from "node:test"
import { admin, oauthCompletion, oauthOptions } from "../src/api/client.ts"

function mockRequests(t, responses) {
  const sent = []
  t.mock.method(globalThis, "fetch", async (url, { method, body }) => {
    sent.push([method, url, body && JSON.parse(body)])
    const response = responses.shift()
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

test("OAuth advanced inputs travel only in the start body and blank fields are omitted", async t => {
  const data = new FormData()
  const flow = { flow_id: "flow", mode: "pkce", state: "state" }
  const sent = mockRequests(t, [flow, flow, { status: "healthy", account_id: "new" }])
  await admin.startOAuth(oauthOptions(data))
  const settings = {
    client_id: "desktop", client_secret: "fixture-secret", redirect_uri: "http://localhost:8085/callback",
    token_url: "https://oauth.example/token",
  }
  for (const [key, value] of Object.entries(settings)) data.set(key, " " + value + " ")
  await admin.startOAuth(oauthOptions(data))
  await admin.completeOAuth(oauthCompletion(flow, "  fixture-code#state\n"))
  assert.deepEqual(sent, [
    ["POST", "/api/admin/oauth/start", {}],
    ["POST", "/api/admin/oauth/start", settings],
    ["POST", "/api/admin/oauth/complete", { flow_id: "flow", code: "fixture-code#state", state: "state" }],
  ])
  const callback_url = "http://localhost:8085/callback?state=state&code=fixture-code#"
  assert.deepEqual(oauthCompletion(flow, "\n" + callback_url + " "), { flow_id: "flow", callback_url })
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
