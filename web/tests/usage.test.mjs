import assert from "node:assert/strict"
import test from "node:test"
import { act, createElement } from "react"
import { admin, api } from "../src/api/client.ts"
import { mounted } from "./mounted.mjs"

const release = "2030-04-02T04:35:00Z"
const totals = {
  input_tokens: 800, cached_input_tokens: 200, cache_creation_tokens: 50, output_tokens: 300, reasoning_tokens: 40,
  api_cost_micros: 250000, equivalent_cost_micros: 1250000, budget_charge_micros: 1000000,
}
const window5h = { kind: "rolling_5h", limit_micros: 1e6, used_micros: 200000, reserved_micros: 100000,
  remaining_micros: 680000, next_release_at: release }
const snapshot = {
  as_of: "2030-04-02T03:35:00Z", status: "active", preset: "invited", today: totals,
  requests: { used: 1, limit: 10 }, active_roots: { used: 1, limit: 2 },
  windows: [
    { ...window5h, kind: "rolling_7d", limit_micros: 5e6, remaining_micros: 4e6 },
    { ...window5h, kind: "rolling_30d", limit_micros: -1, unlimited: true },
    { kind: "daily_api", limit_micros: 0, used_micros: 0, reserved_micros: 0, remaining_micros: 0 },
    window5h,
  ],
}

test("usage client encodes turn IDs and omits blank query parameters", async t => {
  const requests = []
  t.mock.method(globalThis, "fetch", async (path, { method }) => {
    requests.push([method, path])
    return Response.json({ usage: totals, root_turn_id: "a/b" })
  })
  assert.equal((await api.myTurnUsage("a/b")).root_turn_id, "a/b")
  assert.deepEqual(await admin.usage(), totals)
  await admin.usage({ user_id: "a+b", engine: "codex", model: "a b", from: undefined, until: "", limit: 5, cursor: "+/=" })
  assert.deepEqual(requests, [
    ["GET", "/api/usage/me/turns/a%2Fb"], ["GET", "/api/admin/usage"],
    ["GET", "/api/admin/usage?user_id=a%2Bb&engine=codex&model=a+b&limit=5&cursor=%2B%2F%3D"],
  ])
})

test("mounted usage and limits", async t => {
  const { createRoot, server, input, find, byName, action, press, key } = await mounted(t)
  const load = name => server.ssrLoadModule("/src/components/" + name + ".tsx")
  async function mount(t, Component, props, respond) {
    const calls = []
    t.mock.method(globalThis, "fetch", async (path, { method, body }) => {
      const payload = body && JSON.parse(body)
      calls.push([method, path, payload])
      const result = respond(path, payload)
      if (result instanceof Response) return result
      return result == null ? new Response(null, { status: 204 }) : Response.json(result)
    })
    const app = createRoot(find("#root"))
    t.after(async () => { await act(async () => app.unmount()) })
    await act(async () => app.render(createElement(Component, props)))
    return calls
  }

  await t.test("member opens personal usage from chat, refreshes, and keeps the draft", async t => {
    await load("admin/AdminSettings")
    const { AppShell } = await load("layout/AppShell")
    const config = { user: { id: "u", role: "user", username: "Ann" }, policy: {}, sandbox: { state: "paused" } }
    let current = { ...snapshot, account_id: "internal-account", pool_id: "private-pool" }
    const calls = await mount(t, AppShell, { config }, path => path === "/api/threads" ? { threads: [] } : current)
    await input(byName("Message"), "draft")
    const indicator = action("5h: $0.68 left")
    await press(indicator)
    assert.equal(byName("Usage & limits").getAttribute("aria-current"), "page")
    assert.equal(byName("Usage"), null)
    assert.equal(byName("Providers"), null)
    const page = find('[data-slot="settings-page"]')
    assert.match(page.textContent, /Active.*Invited/)
    assert.match(page.textContent, /5h rolling.*\$0\.68 remaining.*\$0\.20 used \+ \$0\.10 reserved \/ \$1\.00/)
    assert.match(page.textContent, /30d rolling.*Unlimited/)
    assert.match(page.textContent, /Daily API.*Blocked \(\$0\)/)
    assert.match(page.textContent, /Requests \/ min1 \/ 10.*Active tasks1 \/ 2/)
    assert.match(page.textContent, /\$1\.25.*Input800.*Cached200.*Output300.*Reasoning40/)
    assert.doesNotMatch(page.textContent, /internal-account|private-pool/)
    assert.equal(page.querySelectorAll('[role="progressbar"]').length, 2)
    assert.ok(page.textContent.includes("Next release " + new Date(release).toLocaleString()))
    current = { ...snapshot, status: "disabled" }
    await press(action("Refresh"))
    assert.match(page.textContent, /Paused/)
    assert.deepEqual(calls.map(c => c[1]), ["/api/threads", "/api/usage/me", "/api/usage/me", "/api/usage/me"])
    await press(byName("Close settings"))
    assert.equal(document.activeElement, indicator)
    assert.equal(byName("Message").value, "draft")
  })

  for (const [label, data, expected] of [
    ["unavailable", new Response(null, { status: 503 }), ""],
    ["unlimited", { ...snapshot, windows: [snapshot.windows[1]] }, ""],
    ["paused", { ...snapshot, status: "disabled", windows: [] }, "Paused"],
    ["exhausted", { ...snapshot, windows: [{ ...window5h, remaining_micros: 0 }] }, "5h: Limit reached"],
  ]) {
    await t.test("chat indicator handles " + label + " usage", async t => {
      const { QuotaIndicator } = await load("chat/QuotaIndicator")
      await mount(t, QuotaIndicator, { running: false, openUsage() {} }, () => data)
      assert.equal(find("#root").textContent, expected)
    })
  }

  await t.test("admin applies presets and custom limits, pauses and resumes others only", async t => {
    const { UserQuotas } = await load("admin/UserQuotas")
    const quota = { revision: 3, daily_api_micros: 1e6, root_turn_api_micros: 1e6, requests_per_minute: 9,
      allowed_models: ["codex:test"] }
    const users = [{ id: "me", username: "Sam" }, { id: "b+", username: "Ben", quota, has_quota_override: true }]
    const calls = await mount(t, UserQuotas, { currentUserId: "me" }, (path, body) => {
      if (path.endsWith("/status")) return { user: { ...users[1], status: body.status } }
      if (body) return { quota: body }
      if (path.endsWith("/invites")) return { invites: [] }
      if (path.endsWith("/users")) return { users }
      return quota
    })
    await press(action("Invited"))
    assert.ok(find("input[name='5h']").disabled)
    assert.equal(find("input[name='30d']").value, "20")
    assert.equal(find("input[name=root]").value, "5")
    await press(byName("30d rolling unlimited"))
    assert.ok(find("input[name='30d']").disabled)
    await press(byName("30d rolling unlimited"))
    assert.equal(find("input[name='30d']").value, "20")
    await press(action("Admin"))
    assert.ok(find("input[name='5h']").disabled)
    assert.equal(find("input[name=rate]").value, "120")
    await press(action("Trusted"))
    await press(action("Apply changes"))
    assert.deepEqual(calls.at(-1), ["PUT", "/api/admin/quotas/default", {
      ...quota, preset: "trusted", rolling_5h_micros: 5e6, rolling_7d_micros: 25e6, rolling_30d_micros: 75e6,
      root_budget_micros: 2e6, daily_api_micros: 2e6, root_turn_api_micros: 1e6, requests_per_minute: 30,
      max_active_roots: 2, max_parallel_requests: 4, allow_api_fallback: true,
    }])
    const pauses = [...document.querySelectorAll("button")].filter(b => b.textContent === "Pause")
    assert.ok(pauses[0].disabled)
    await press(pauses[1])
    assert.deepEqual(calls.at(-1), ["PUT", "/api/admin/users/b%2B/status", { status: "disabled" }])
    assert.match(find("#root").textContent, /BenPaused/)
    await press(action("Resume"))
    assert.deepEqual(calls.at(-1), ["PUT", "/api/admin/users/b%2B/status", { status: "active" }])
    const ben = [...document.querySelectorAll('[data-slot="settings-disclosure"]')].at(-1)
    const button = label => [...ben.querySelectorAll("button")].find(b => b.textContent === label)
    await press(button("Edit"))
    await press(button("Invited"))
    await press(ben.querySelector('[aria-label="5h rolling unlimited"]'))
    await input(ben.querySelector("input[name='5h']"), "0.123456")
    await press(ben.querySelector('[aria-label="30d rolling unlimited"]'))
    await press(ben.querySelector('[role="switch"]:not([aria-label])'))
    await press(action("Apply personal limits"))
    assert.deepEqual(calls.at(-1), ["PUT", "/api/admin/quotas/b%2B", {
      ...quota, status: "active", preset: "custom", rolling_5h_micros: 123456, rolling_7d_micros: -1,
      rolling_30d_micros: -1, root_budget_micros: 5e6, daily_api_micros: 20e6, root_turn_api_micros: 5e6,
      requests_per_minute: 30, max_active_roots: 1, max_parallel_requests: 4, allow_api_fallback: true,
    }])
  })

  await t.test("workspace analytics keep range and totals across cursor pages and group by server buckets", async t => {
    const { UsageOverview } = await load("admin/UsageOverview")
    const bucket = { ...totals, attempts: 4, reserved_micros: 125000 }
    const attempt = { ...totals, id: "a", model: "First", engine: "codex", status: "succeeded",
      auth_kind: "oauth_subscription", cost_source: "price_table", cost_micros: 250000 }
    const usage = { ...totals, cost_micros: 250000, reserved_micros: 125000, unpriced_attempts: 1, unmetered_attempts: 2,
      by_user: [{ ...bucket, key: "u", label: "Ann" }], by_engine: [{ ...bucket, key: "codex" }],
      by_model: [{ ...bucket, key: "test-model" }], attempts: [attempt], next_cursor: "x+/=" }
    const calls = await mount(t, UsageOverview, {}, path => ({ usage: path.includes("cursor=")
      ? { attempts: [{ ...attempt, id: "b", model: "Second" }], cost_micros: 90e6 } : usage }))
    const params = () => new URL(calls.at(-1)[1], location.href).searchParams
    const content = () => find("#root").textContent
    assert.match(content(), /API cash cost\$0.25.*Subscription equiv. cost\$1.25.*In-flight reserved\$0.125/)
    assert.match(content(), /1 unpriced.*2 unmetered/)
    assert.match(content(), /Ann.*First.*Subscription.*price table/)
    await key(action("By engine"), "Enter")
    assert.equal(find("tbody td").textContent, "codex")
    await key(action("By model"), "Enter")
    assert.equal(find("tbody td").textContent, "test-model")
    const from = params().get("from")
    await press(action("Load more"))
    assert.equal(params().get("cursor"), "x+/=")
    assert.equal(params().get("from"), from)
    assert.match(content(), /API cash cost\$0.25.*First.*Second/)
    assert.equal(action("Load more"), undefined)
    for (const [label, days] of [["7d", 7], ["30d", 30], ["24h", 1], ["All", 0]]) {
      await key(action(label), "Enter")
      assert.equal(params().has("cursor"), false)
      if (days) assert.ok(Math.abs(Date.now() - Date.parse(params().get("from")) - days * 86400000) < 5000)
      else assert.equal(params().has("from"), false)
      assert.doesNotMatch(content(), /Second/)
    }
  })

  await t.test("subscription sharing saves caps, reserve and concurrency without replacing credentials", async t => {
    const { AccountForm } = await load("admin/AccountForm")
    const account = { id: "a", status: "healthy", pool_id: "p", engine_family: "codex", auth_kind: "oauth_subscription",
      priority: 2, base_url: "https://example.org", metadata: { label: "Work", access_scope: "owner_only" } }
    const calls = await mount(t, AccountForm, { provider: { engine: "codex" }, pools: [{ id: "p", name: "Default" }],
      account, ensurePool: async id => id, saved() {} }, () => null)
    await press(action("Advanced"))
    await key(byName("Access scope"), "Enter")
    await key([...document.querySelectorAll("[role=option]")].find(o => o.textContent === "Shared"), "Enter")
    assert.equal(action("Save changes").disabled, false)
    await input(find("input[name=shared_5h_micros]"), "1.000001")
    await press(byName("Shared 7d cap unlimited"))
    await input(find("input[name=owner_reserve_percent]"), "20")
    await input(find("input[name=max_parallel_requests]"), "3")
    await press(action("Advanced"))
    await press(action("Save changes"))
    assert.deepEqual(calls[0], ["PUT", "/api/admin/accounts", { ...account, metadata: {
      label: "Work", access_scope: "shared", shared_5h_micros: 1000001, shared_7d_micros: -1,
      owner_reserve_percent: 20, max_parallel_requests: 3,
    } }])
  })

  await t.test("typed denials retain projected messages and show recovery with execution details hidden", async t => {
    const { AssistantTurn } = await load("chat/AssistantTurn")
    const app = createRoot(find("#root"))
    t.after(async () => { await act(async () => app.unmount()) })
    for (const [code, hint] of [
      ["quota_window_exceeded", "Usage & limits"], ["quota_root_exceeded", "smaller request"],
      ["rate_limited", "Wait"], ["concurrency_exceeded", "active task"], ["model_not_allowed", "allowed model"],
      ["user_disabled", "resume your account"], ["capacity_unavailable", "Try again later"],
    ]) {
      const error = { code, message: "Request denied.", retry_after_seconds: 45, next_release_at: release }
      const turn = { turn_id: "t", status: "failed", error }
      await act(async () => app.render(createElement(AssistantTurn, { turn, details: false })))
      const alert = find('[role="alert"]').textContent
      for (const expected of ["Request denied.", hint, "Retry after 45 seconds", new Date(release).toLocaleString()]) {
        assert.ok(alert.includes(expected), alert)
      }
    }
  })
})
