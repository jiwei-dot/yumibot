import assert from "node:assert/strict"
import test from "node:test"
import { act, createElement, useState } from "react"
import { mounted } from "./mounted.mjs"

const codex = { engine: "codex", name: "Codex", available: true, models: [
  { id: "gpt-5.3-codex", name: "GPT-5.3 Codex", efforts: ["low", "medium", "high", "xhigh", "max"], default_effort: "high" },
  { id: "old", name: "Earlier GPT", legacy: true },
  { id: "hidden", name: "Hidden GPT", hidden: true },
] }
const claude = { engine: "claude", name: "Claude Code", models: [
  { id: "sonnet", name: "Claude Sonnet", efforts: ["low", "high"] },
  { id: "simple", name: "Simple" },
] }
const config = {
  user: { id: "alice", username: "Alice", role: "user" },
  policy: { allow_model_selection: true },
  sandbox: { state: "paused" },
  model_catalog: [codex, claude,
    { engine: "grok", name: "Grok", available: false, models: [{ id: "offline", name: "Unavailable" }] }],
}

test("mounted model picker", async t => {
  const { createRoot, server, find, byName, action, input, press, key } = await mounted(t)
  const { Composer } = await server.ssrLoadModule("/src/components/chat/Composer.tsx")
  const trigger = () => byName("Model")
  const search = () => byName("Search models")
  const open = () => press(trigger())
  const send = async value => {
    await input(byName("Message"), value)
    await press(byName("Send"))
  }

  async function mount(t, overrides = {}, component = Composer) {
    localStorage.clear()
    const app = createRoot(find("#root"))
    const sent = []
    const props = { onSend: async data => { sent.push(data) }, openProviders: t.mock.fn(), reload: async () => {} }
    const render = options => act(async () => app.render(createElement(component, {
      ...props, config: { ...config, ...options },
    })))
    t.after(async () => { await act(async () => app.unmount()) })
    await render(overrides)
    return { sent, render, ...props }
  }

  await t.test("disabled policy removes the entire picker and sends only the prompt", async t => {
    const { sent } = await mount(t, { policy: { allow_model_selection: false } })
    assert.equal(trigger(), null)
    assert.equal(find('[data-slot="popover-content"]'), null)
    assert.doesNotMatch(document.body.textContent, /Auto/)
    await send("hello")
    assert.deepEqual(sent, [{ prompt: "hello" }])
  })

  await t.test("catalog, cross-provider search, IME, legacy expansion and keyboard selection", async t => {
    const { sent } = await mount(t)
    await input(byName("Message"), "draft")
    assert.equal(trigger().textContent, "Auto")
    await open()
    assert.equal(document.activeElement, search())
    assert.ok(byName("Codex") && byName("Claude Code"))
    assert.equal(byName("Grok"), null)
    assert.equal(byName("Manage providers"), null)
    assert.equal(byName("Hidden GPT"), null)
    assert.equal(byName("Earlier GPT"), null)
    await press(action("Show more"))
    assert.ok(byName("Earlier GPT"))
    await press(byName("Claude Code"))
    await input(search(), "old")
    assert.ok(byName("Earlier GPT"))
    await input(search(), "hidden")
    assert.equal(byName("Hidden GPT"), null)
    await input(search(), "offline")
    assert.equal(byName("Unavailable"), null)
    await input(search(), "GPT-5.3")
    await key(search(), "Enter", { isComposing: true })
    assert.equal(trigger().textContent, "Auto")
    assert.equal(sent.length, 0)
    await key(search(), "1", { ctrlKey: true })
    assert.equal(trigger().textContent, "GPT-5.3 CodexHigh")
    assert.ok(byName("Thinking Level"))
    assert.ok(action("Max"))
    await press(action("Extra"))
    assert.equal(trigger().textContent, "GPT-5.3 CodexExtra")
    assert.equal(search(), null)
    await press(byName("Send"))
    assert.deepEqual(sent, [{ prompt: "draft", model: "codex:gpt-5.3-codex", effort: "xhigh" }])
    assert.deepEqual(JSON.parse(localStorage.getItem("yumibot.effort.alice")), { "codex:gpt-5.3-codex": "xhigh" })
  })

  await t.test("effort is per model, survives reselection, and Auto clears outgoing fields", async t => {
    const { sent, render } = await mount(t)
    await open()
    await press(byName("GPT-5.3 Codex"))
    await press(action("Extra"))
    await open()
    await press(byName("Claude Code"))
    await press(byName("Claude Sonnet"))
    assert.equal(action("Extra"), undefined)
    assert.equal(trigger().textContent, "Claude Sonnet")
    await press(byName("Simple"))
    await send("simple")
    assert.deepEqual(sent[0], { prompt: "simple", model: "claude:simple" })
    await open()
    await press(byName("Codex"))
    await press(byName("GPT-5.3 Codex"))
    assert.equal(action("Extra").getAttribute("aria-pressed"), "true")
    await press(action("Auto"))
    await send("auto")
    assert.deepEqual(sent[1], { prompt: "auto" })
    await render({ user: { ...config.user, id: "bob" } })
    await open()
    await press(byName("GPT-5.3 Codex"))
    assert.equal(action("High").getAttribute("aria-pressed"), "true")
  })

  await t.test("DeepSeek appears in the live catalog and sends each advertised thinking level", async t => {
    const { sent, render } = await mount(t)
    const efforts = ["off", "low", "high", "max"]
    const dsh = { engine: "dsh", name: "DeepSeek Harness", available: true, models: [
      { id: "deepseek-v4-pro", name: "DeepSeek V4 Pro", efforts, default_effort: "high" },
      { id: "deepseek-v4-flash", name: "DeepSeek V4 Flash" },
    ] }
    await open()
    assert.equal(byName("DeepSeek"), null)
    await render({ model_catalog: [codex, dsh] })
    const provider = byName("Model providers").querySelector('[aria-label="DeepSeek"]')
    const icon = provider.querySelector('svg[fill="currentColor"] path').getAttribute("d")
    assert.ok(icon)
    await press(provider)
    assert.ok(byName("DeepSeek V4 Flash"))
    assert.equal(byName("GPT-5.3 Codex"), null)
    await press(byName("DeepSeek V4 Pro"))
    const levels = ["Off", "Low", "High", "Max"]
    assert.deepEqual([...byName("Thinking Level").querySelectorAll("button")].map(b => b.textContent), levels)
    assert.equal(action("High").getAttribute("aria-pressed"), "true")
    for (const [index, effort] of efforts.entries()) {
      if (index) await open()
      await press(action(levels[index]))
      assert.equal(trigger().textContent, "DeepSeek V4 Pro" + levels[index])
      assert.equal(trigger().querySelector("svg path").getAttribute("d"), icon)
      await send("hello")
      assert.deepEqual(sent.at(-1), { prompt: "hello", model: "dsh:deepseek-v4-pro", effort })
    }
  })

  await t.test("favorites are scoped to the user and intersected with the live catalog", async t => {
    const { render } = await mount(t)
    await open()
    await press(byName("Favorite GPT-5.3 Codex"))
    assert.deepEqual(JSON.parse(localStorage.getItem("yumibot.favorites.alice")), ["codex:gpt-5.3-codex"])
    await press(byName("Favorites"))
    assert.ok(byName("GPT-5.3 Codex"))
    await render({ user: { ...config.user, id: "bob" } })
    assert.equal(byName("GPT-5.3 Codex"), null)
    assert.equal(localStorage.getItem("yumibot.favorites.bob"), null)
    await render({})
    assert.ok(byName("GPT-5.3 Codex"))
    await press(byName("Favorite GPT-5.3 Codex"))
    assert.equal(byName("GPT-5.3 Codex"), null)
    await press(byName("Codex"))
    await press(byName("Favorite GPT-5.3 Codex"))
    await press(byName("Favorites"))
    await render({ model_catalog: [{ ...codex, models: codex.models.map(m => ({ ...m, hidden: true })) }, claude] })
    assert.equal(byName("GPT-5.3 Codex"), null)
  })

  await t.test("removed models and revoked policy reset selection even after restoration", async t => {
    const { render, sent } = await mount(t)
    for (const change of [{ model_catalog: [claude] }, { policy: { allow_model_selection: false } }]) {
      await open()
      await press(byName("GPT-5.3 Codex"))
      await press(action("Extra"))
      await render(change)
      if (change.policy) assert.equal(trigger(), null)
      else assert.equal(trigger().textContent, "Auto")
      await render({})
      assert.equal(trigger().textContent, "Auto")
      await send("next")
      assert.deepEqual(sent.at(-1), { prompt: "next" })
    }
  })

  await t.test("empty state offers provider setup only to admins", async t => {
    const { render, openProviders } = await mount(t, { model_catalog: [] })
    await open()
    assert.match(document.body.textContent, /No providers connected yet\./)
    assert.equal(action("Open Providers"), undefined)
    assert.equal(byName("Manage providers"), null)
    await render({ user: { ...config.user, role: "admin" }, model_catalog: [] })
    await press(action("Open Providers"))
    assert.equal(openProviders.mock.callCount(), 1)
    assert.equal(search(), null)
  })

  await t.test("admin plus opens Providers, hiding the selected model resets to Auto and retains the draft", async t => {
    await server.ssrLoadModule("/src/components/admin/AdminSettings.tsx")
    const { AppShell } = await server.ssrLoadModule("/src/components/layout/AppShell.tsx")
    const data = {
      "/api/threads": { threads: [] }, "/api/admin/pools": { pools: [] }, "/api/admin/accounts": { accounts: [] },
      "/api/admin/runtime": { auto_engine_order: [] }, "/api/admin/providers/claude/models": claude,
    }
    const writes = []
    t.mock.method(globalThis, "fetch", async (path, { method, body }) => {
      if (method === "PUT") {
        writes.push([path, JSON.parse(body)])
        return Response.json({ ...claude, revision: 1, models: [{ ...claude.models[0], hidden: true }, claude.models[1]] })
      }
      return Response.json(data[path])
    })
    function Workspace({ config }) {
      const [live, setLive] = useState(config)
      return createElement(AppShell, { config: live, reload: async () => {
        setLive({ ...config, model_catalog: [codex, { ...claude, models: [claude.models[1]] }] })
      } })
    }
    await mount(t, { user: { ...config.user, role: "admin" } }, Workspace)
    await input(byName("Message"), "keep me")
    await open()
    await press(byName("Claude Code"))
    await press(byName("Claude Sonnet"))
    await press(action("High"))
    assert.equal(trigger().textContent, "Claude SonnetHigh")
    await open()
    await press(byName("Manage providers"))
    assert.equal(search(), null)
    assert.equal(byName("Providers").getAttribute("aria-current"), "page")
    assert.ok(byName("Filter models"))
    await press(byName("Claude Sonnet"))
    assert.deepEqual(writes, [["/api/admin/providers/claude/models", {
      revision: 0, hidden_models: ["sonnet"], custom_models: [],
    }]])
    await press(byName("Close settings"))
    assert.equal(trigger().textContent, "Auto")
    assert.equal(byName("Message").value, "keep me")
    assert.equal(document.activeElement, trigger())
  })
})
