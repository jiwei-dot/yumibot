import assert from "node:assert/strict"
import test from "node:test"
import { act, createElement } from "react"
import { applyUpdate, groupTurns } from "../src/api/events.ts"
import { mounted } from "./mounted.mjs"

const root = { turn_id: "root", status: "running", engine: "codex", model: "demo" }
const start = "2026-01-01T01:00:00Z"
const end = "2026-01-01T01:00:12Z"
const event = (sequence, kind, data) => ({ turn_id: root.turn_id, sequence, kind, ...data })
const detail = (sequence, work, text) => event(sequence, "detail", { work, text })
const answer = event(4, "answer", { text: "**Hello**" })
const succeeded = event(5, "status", { status: "succeeded" })
const child = { turn_id: "child", parent_turn_id: "root", status: "succeeded",
  events: [{ turn_id: "child", sequence: 1, kind: "answer", text: "Reviewed the changes" }] }

test("child turns attach only to the correct root, including out-of-order history", () => {
  const other = { ...root, turn_id: "other" }
  const nested = { ...child, parent_turn_id: "child", turn_id: "nested" }
  assert.deepEqual(groupTurns([nested, child, other, root]), [
    { turn: other, subagents: undefined }, { turn: root, subagents: [nested, child] },
  ])
  assert.deepEqual(applyUpdate([other], child), [other])
  assert.deepEqual(applyUpdate([root], child), [root, child])
})

test("turn projection and mounted chat", async t => {
  const { window, createRoot, server, find, byName, press } = await mounted(t)
  const { deriveTurnView } = await server.ssrLoadModule("/src/components/chat/deriveTurnView.ts")
  const { AssistantTurn } = await server.ssrLoadModule("/src/components/chat/AssistantTurn.tsx")
  await server.ssrLoadModule("/src/components/chat/MarkdownAnswer.tsx")
  const container = find("#root")
  const trace = () => find('[data-slot="trace"]')
  const trigger = () => find('[data-slot="trace-trigger"]')
  const rows = () => [...document.querySelectorAll('[data-slot="trace-step"]')]

  function mount(t, Component = AssistantTurn) {
    const app = createRoot(container)
    t.after(() => act(async () => app.unmount()))
    return props => act(async () => app.render(createElement(Component, props)))
  }

  await t.test("exact five-event replay renders only the answer and footer in either mode", async t => {
    const render = mount(t)
    const turn = { ...root, status: "succeeded", events: [
      event(1, "status", { status: "running" }), event(2, "status", { status: "running" }),
      event(3, "progress", { text: "Working…" }), answer, succeeded,
    ] }
    for (const details of [true, false]) {
      assert.deepEqual(deriveTurnView(turn, details).workItems, [])
      await render({ turn, details })
      assert.equal(trace(), null)
      assert.equal(trigger(), null)
      assert.doesNotMatch(container.textContent, /Working|Completed|Waiting/)
      assert.equal(find('[data-streamdown="strong"]').textContent, "Hello")
    }
  })

  await t.test("compact mode shimmers once until streaming begins and never exposes work or models", async t => {
    const render = mount(t)
    const turn = { ...root, events: [detail(1, { kind: "command", target: "private" })] }
    const view = deriveTurnView(turn, false, [child])
    assert.deepEqual([view.workItems, view.subagents, view.currentActivity], [[], [], undefined])
    await render({ turn, details: false })
    assert.equal(container.textContent, "Working…")
    assert.equal(container.querySelectorAll(".shimmer").length, 1)
    for (const status of ["running", "succeeded"]) {
      await render({ turn: { ...turn, status, events: [...turn.events, answer] }, details: false })
      assert.equal(trigger(), null)
      assert.doesNotMatch(container.textContent, /Working|private|codex|demo/)
      assert.equal(!!byName("Copy"), status === "succeeded")
    }
  })

  await t.test("live clock ticks, simple reply removes trace, Copy uses only the raw Markdown", async t => {
    const render = mount(t)
    let now = Date.parse(start) + 11000
    t.mock.method(Date, "now", () => now)
    const interval = t.mock.method(window, "setInterval", () => 1)
    const turn = { ...root, created_at: start }
    await render({ turn, details: true })
    assert.equal(container.textContent, "Working for 11s")
    assert.equal(interval.mock.calls[0].arguments[1], 1000)
    now += 1000
    await act(async () => interval.mock.calls[0].arguments[0]())
    assert.equal(container.textContent, "Working for 12s")
    await render({ turn: { ...turn, status: "succeeded", events: [answer, { ...succeeded, time: end }] }, details: true })
    assert.equal(trace(), null)
    assert.equal(find("time").dateTime, end)
    assert.equal(find("time").title, new Date(end).toLocaleString())
    assert.equal(find("footer span").textContent, "codex · demo")
    assert.match(find("footer").className, /group-hover:opacity-100/)
    assert.match(find("footer").className, /hover:none/)
    assert.equal(find('[data-slot="badge"]'), null)
    const writeText = t.mock.fn(async () => {})
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } })
    t.after(() => { delete navigator.clipboard })
    const timeout = t.mock.method(window, "setTimeout", () => 1)
    await press(byName("Copy"))
    assert.deepEqual(writeText.mock.calls[0].arguments, ["**Hello**"])
    assert.ok(byName("Copied").querySelector(".lucide-check"))
    const reset = timeout.mock.calls.find(call => call.arguments[1] === 1500)
    await act(async () => reset.arguments[0]())
    assert.ok(byName("Copy"))
  })

  await t.test("legacy noise, repeated executions, phase updates and timestamp fallback", () => {
    const command = { kind: "command", target: "pwd" }
    const events = ["Working…", "Waiting...", "reasoning", "agent_message", "command_execution", " ", "step", "step"]
      .map((text, index) => event(index, "progress", { text, time: index === 0 ? start : undefined }))
    events.push(detail(8, { ...command, id: "a", phase: "running" }), detail(9, { ...command, id: "b", phase: "running" }),
      detail(10, { kind: "command", id: "a", phase: "failed" }), detail(11, command), detail(12, command),
      event(13, "answer", { time: end, text: "OK" }))
    const view = deriveTurnView({ ...root, events, status: "canceled" }, true)
    assert.deepEqual(view.workItems.map(item => [item.text, item.phase]), [
      ["step", undefined], ["pwd", "failed"], ["pwd", "canceled"], ["pwd", undefined], ["pwd", undefined],
    ])
    assert.equal(view.startedAt, start)
    assert.equal(view.finishedAt, end)
    assert.equal(events[8].work.phase, "running")
  })

  await t.test("live work collapses on completion, retains manual toggles and shows four semantic steps", async t => {
    const render = mount(t)
    const command = { kind: "command", id: "cmd", target: "npm run build" }
    const events = [
      detail(1, { kind: "reasoning" }, "Checking the build"),
      detail(2, { ...command, phase: "running" }),
      detail(3, { kind: "file", name: "Edit", target: "src/main.ts" }),
      detail(4, { kind: "delegation", id: child.turn_id, name: "Review" }),
    ]
    const turn = { ...root, created_at: start, events }
    await render({ turn, details: true })
    assert.match(trace().textContent, /Running npm run build/)
    assert.equal(rows().length, 0)
    await press(trigger())
    assert.equal(rows().length, 4)
    const done = { ...turn, status: "succeeded", events: [...events,
      detail(5, { ...command, phase: "succeeded" }), { ...succeeded, sequence: 6, time: end },
      event(7, "answer", { text: "Done", time: "2026-01-01T01:00:14Z" })] }
    const props = { turn: done, details: true, subagents: [child] }
    await render(props)
    assert.equal(trigger().textContent, "Worked for 12s · 4 steps")
    assert.equal(trigger().getAttribute("aria-expanded"), "false")
    await press(trigger())
    await render({ ...props, turn: { ...done } })
    assert.equal(rows().length, 4)
    for (const [i, icon] of ["brain", "terminal", "square-pen", "bot"].entries()) {
      assert.ok(rows()[i].querySelector(".lucide-" + icon), icon)
    }
    assert.doesNotMatch(trace().innerHTML, /before:border-l|\|/)
    assert.match(trace().textContent, /Reviewed the changes/)
    assert.match(rows()[1].textContent, /Ran npm run build/)
    await press(rows()[1].querySelector("button"))
    assert.equal(find("pre").textContent, command.target)
    await press(trigger())
    assert.equal(rows().length, 0)
  })

  await t.test("untimed work shows a count, expandable reasoning and distinct file, tool and failure icons", async t => {
    const render = mount(t)
    const summary = "Checking dependencies. ".repeat(8).trim()
    const turn = { ...root, status: "failed", events: [
      detail(1, { kind: "reasoning" }, summary),
      detail(2, { kind: "file", name: "Read", target: "README.md" }),
      detail(3, { kind: "tool", name: "grep", target: "TODO" }),
      detail(4, { kind: "tool", name: "Inspect", target: "modules" }),
      detail(5, { kind: "command", phase: "running", target: "npm test" }),
    ] }
    await render({ turn, details: true })
    assert.equal(trigger().textContent, "5 steps")
    await press(trigger())
    assert.ok(rows()[1].querySelector(".lucide-file-text"))
    assert.ok(rows()[2].querySelector(".lucide-search"))
    assert.ok(rows()[3].querySelector(".lucide-wrench"))
    assert.ok(rows()[4].querySelector(".lucide-circle-alert.text-destructive"))
    await press(rows()[0].querySelector("button"))
    assert.equal(rows()[0].querySelector("p").textContent, summary)
  })

  function captureSocket(t) {
    let socket
    const original = globalThis.WebSocket
    globalThis.WebSocket = class { constructor() { socket = this } close() {} }
    t.after(() => { globalThis.WebSocket = original })
    return () => socket
  }

  await t.test("child socket frames stay under their parent in ChatThread", async t => {
    const { ChatThread } = await server.ssrLoadModule("/src/components/chat/ChatThread.tsx")
    const socket = captureSocket(t)
    const turn = { ...root, prompt: "Hello", events: [detail(1, { kind: "command", target: "private" })] }
    t.mock.method(globalThis, "fetch", async () => Response.json({ turns: [turn] }))
    const render = mount(t, ChatThread)
    const config = { user: { id: "u" }, policy: { show_execution_details: true } }
    await render({ id: "t", config })
    await act(async () => socket().onmessage({ data: JSON.stringify(child) }))
    assert.equal(container.querySelectorAll("article").length, 1)
    await press(trigger())
    assert.equal(rows().length, 2)
    assert.match(trace().textContent, /Reviewed the changes/)
  })

  await t.test("policy changes clear projections, disconnect stale sockets and reject late detailed history", async t => {
    const { useConversation } = await server.ssrLoadModule("/src/components/chat/useConversation.ts")
    const socket = captureSocket(t)
    const turn = { ...root, prompt: "Hello", events: [detail(1, { kind: "command", target: "private" })] }
    const pending = Promise.withResolvers()
    const stale = Promise.withResolvers()
    const request = t.mock.method(globalThis, "fetch", async () => Response.json({ turns: [turn] }))
    let turns
    function Probe({ details }) {
      turns = useConversation("t", () => {}, details).turns
      return null
    }
    const probe = mount(t, Probe)
    await probe({ details: true })
    assert.equal(turns[0].engine, "codex")
    const previous = socket()
    request.mock.mockImplementationOnce(() => stale.promise)
    await act(async () => previous.onopen())
    request.mock.mockImplementationOnce(() => pending.promise)
    await probe({ details: false })
    assert.deepEqual(turns, [])
    assert.equal(previous.onmessage, null)
    await act(async () => pending.resolve(Response.json({ turns: [turn, child] })))
    await act(async () => stale.resolve(Response.json({ turns: [turn, child] })))
    await act(async () => socket().onmessage({ data: JSON.stringify({ ...turn, prompt: undefined }) }))
    assert.equal(turns.length, 1)
    assert.doesNotMatch(JSON.stringify(turns), /private|engine|model|work|child/)
    assert.equal(turns[0].prompt, "Hello")
    await probe({ details: true })
    assert.equal(turns[0].engine, "codex")
    assert.equal(request.mock.callCount(), 4)
    assert.notEqual(previous, socket())
  })

  await t.test("manual provider discovery requests refresh=1 and handles an empty disconnected catalog", async t => {
    const { ProviderModelsSection } = await server.ssrLoadModule("/src/components/admin/ProviderModelsSection.tsx")
    const render = mount(t, ProviderModelsSection)
    const pending = Promise.withResolvers()
    const path = "/api/admin/providers/codex/models"
    const catalog = { engine: "codex", name: "Codex", models: [], revision: 0, available: false }
    const reload = t.mock.fn(async () => {})
    const request = t.mock.method(globalThis, "fetch", async url => url === path ? Response.json(catalog) : pending.promise)
    await render({ engine: "codex", allowSelection: true, reload })
    assert.match(container.textContent, /Connect an account above to load available models\./)
    assert.match(container.textContent, /Add custom model/)
    await press(byName("Refresh models"))
    assert.ok(byName("Refresh models").disabled)
    assert.ok(byName("Refresh models").querySelector(".animate-spin"))
    assert.deepEqual(request.mock.calls.map(call => call.arguments[0]), [path, path + "?refresh=1"])
    await act(async () => pending.resolve(Response.json({ ...catalog, available: true, models: [{ id: "live", name: "Live" }] })))
    assert.ok(byName("Live"))
    assert.equal(reload.mock.callCount(), 1)
    assert.equal(byName("Refresh models").disabled, false)
    assert.doesNotMatch(container.textContent, /Connect an account above/)
  })

  await t.test("sandbox markdown images preview inline and workspace links download safely", async t => {
    const { resolveWorkspacePath } = await server.ssrLoadModule("/src/components/chat/sandboxLinks.ts")
    assert.equal(resolveWorkspacePath("sandbox:/workspace/ti-hu.png", true), "ti-hu.png")
    assert.equal(resolveWorkspacePath("file:///workspace/sub/a%20b.svg", false), "sub/a b.svg")
    assert.equal(resolveWorkspacePath("/workspace/chart.png", true), "chart.png")
    assert.equal(resolveWorkspacePath("./local.png", true), "local.png")
    assert.equal(resolveWorkspacePath("ti-hu.png", true), "ti-hu.png")
    assert.equal(resolveWorkspacePath("sandbox:/workspace/../etc/passwd", true), null)
    assert.equal(resolveWorkspacePath("javascript:alert(1)", true), null)
    assert.equal(resolveWorkspacePath("https://example.com/a.png", true), null)

    const render = mount(t)
    const md = [
      "### 《醍醐，骑向夏天》",
      "",
      "![醍醐骑车](sandbox:/workspace/ti-hu.png)",
      "",
      "[下载 SVG](sandbox:/workspace/ti-hu.svg) · [外部链接](https://example.com) · [危险](javascript:alert(1))",
      "",
      "`sandbox:/workspace/literal.png`",
    ].join("\n")
    const turn = { ...root, status: "succeeded", events: [event(1, "answer", { text: md }), succeeded] }
    await render({ turn, details: true })
    assert.doesNotMatch(container.textContent, /Image blocked/)
    const img = find('img[alt="醍醐骑车"]')
    assert.ok(img, "expected sandbox image to render inline")
    assert.equal(img.getAttribute("src"), "/api/sandbox/preview?path=ti-hu.png")
    const dl = [...container.querySelectorAll("a")].find(a => a.textContent.includes("下载 SVG"))
    assert.ok(dl, "expected sandbox download link")
    assert.equal(dl.getAttribute("href"), "/api/sandbox/download?path=ti-hu.svg")
    assert.equal(dl.hasAttribute("download"), true)
    const ext = [...container.querySelectorAll("a")].find(a => a.textContent.includes("外部链接"))
    assert.equal(ext.getAttribute("href"), "https://example.com/")
    assert.equal(ext.hasAttribute("download"), false)
    assert.match(container.querySelector("code").textContent, /sandbox:\/workspace\/literal\.png/)
  })

  await t.test("articles and the sticky composer share one scroll column and Jump to latest resumes following", async t => {
    const { ChatThread } = await server.ssrLoadModule("/src/components/chat/ChatThread.tsx")
    captureSocket(t)
    const turn = { ...root, prompt: "Hello", status: "succeeded", events: [answer, succeeded] }
    t.mock.method(globalThis, "fetch", async () => Response.json({ turns: [turn] }))
    let resize
    t.mock.method(globalThis, "ResizeObserver", class extends ResizeObserver {
      constructor(callback) { super(); resize = callback }
    })
    await mount(t, ChatThread)({ id: "t", config: { user: { id: "u" }, policy: {} } })
    const column = find("article").parentElement
    const viewport = column.parentElement
    const dock = find("form").parentElement
    assert.ok(viewport.classList.contains("overflow-y-auto"))
    for (const token of ["mx-auto", "w-full", "max-w-3xl", "px-5", "sm:px-8"]) {
      assert.ok(column.classList.contains(token), token)
    }
    assert.equal(dock.parentElement, column)
    assert.ok(dock.matches(".sticky.bottom-0.z-10"))
    assert.doesNotMatch(dock.className, /(?:^|[\s:])(?:max-w|p[xlr]?|m[xlr]?)-/)

    // JSDOM has no layout or automatic scroll events.
    Object.defineProperties(viewport, {
      scrollHeight: { value: 1200, writable: true },
      clientHeight: { value: 400 },
    })
    const scroll = () => act(async () => { viewport.dispatchEvent(new window.Event("scroll")) })
    viewport.scrollTop = 200
    await scroll()
    await act(async () => resize())
    assert.equal(viewport.scrollTop, 200)
    const jump = byName("Jump to latest")
    assert.equal(jump.parentElement, dock)
    await press(jump)
    assert.ok(viewport.scrollTop >= 800)
    await scroll()
    assert.equal(byName("Jump to latest"), null)
    viewport.scrollHeight = 1800
    await act(async () => resize())
    assert.ok(viewport.scrollTop >= 1400)
  })

  await t.test("sending renders the user prompt optimistically and rolls back cleanly on error", async t => {
    const { ChatThread } = await server.ssrLoadModule("/src/components/chat/ChatThread.tsx")
    captureSocket(t)
    const sendPromise = Promise.withResolvers()
    let calls = 0
    t.mock.method(globalThis, "fetch", async (url, init) => {
      calls++
      if (init?.method === "POST" && String(url).endsWith("/turns")) return sendPromise.promise
      return Response.json({ turns: [] })
    })
    const render = mount(t, ChatThread)
    const config = {
      user: { id: "u", role: "user" },
      policy: { allow_model_selection: false, show_execution_details: false, allow_multi_agent: false },
      model_catalog: [],
    }
    await render({ id: "t-opt", config, openProviders: () => {}, onCreated: () => {} })
    const input = find('textarea[aria-label="Message"]')
    const setter = Object.getOwnPropertyDescriptor(window.HTMLTextAreaElement.prototype, "value").set
    await act(async () => {
      setter.call(input, "Instant message")
      input.dispatchEvent(new window.Event("input", { bubbles: true }))
    })
    await press(byName("Send"))
    // Immediately cleared and rendered BEFORE the POST resolves!
    assert.equal(input.value, "")
    assert.equal(find("article").nextElementSibling, input.closest(".sticky"))
    assert.match(container.textContent, /Instant message/)
    assert.match(container.textContent, /Working…/)
    // Now reject the POST -> rollback bubble and restore draft
    await act(async () => {
      sendPromise.resolve(new Response(JSON.stringify({ error: { message: "boom" } }), { status: 500 }))
      await new Promise(r => setTimeout(r, 0))
    })
    assert.equal(input.value, "Instant message")
    assert.equal(container.querySelectorAll("article").length, 0)
    assert.ok(calls >= 2)
  })
})
