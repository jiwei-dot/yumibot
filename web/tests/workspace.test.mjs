import assert from "node:assert/strict"
import test from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { fileURLToPath } from "node:url"
import { act, createElement } from "react"
import { mounted } from "./mounted.mjs"

test("workspace shell", async t => {
  const { createRoot, server, find, byName, action, press, input, key, window } = await mounted(t, {
    "@novnc/novnc": fileURLToPath(new URL("./fake-rfb.mjs", import.meta.url)),
  })
  globalThis.matchMedia = () => ({ matches: true, addEventListener() {}, removeEventListener() {} })
  const sockets = new Set()
  globalThis.WebSocket = class {
    constructor() { sockets.add(this) }
    close() { sockets.delete(this) }
  }
  const { default: RFB } = await server.ssrLoadModule("/tests/fake-rfb.mjs")
  const { AppShell } = await server.ssrLoadModule("/src/components/layout/AppShell.tsx")
  const { api } = await server.ssrLoadModule("/src/api/client.ts")
  const config = { user: { username: "Ann", role: "user" }, policy: {}, sandbox: { id: "s", state: "running" } }
  const settle = () => act(async () => { await delay(10) })
  const send = (thread_id, thread_revision, thread_status) => act(async () => {
    const data = JSON.stringify({ thread_id, thread_revision, thread_status, turn_id: "turn", status: "running" })
    for (const socket of sockets) socket.onmessage({ data })
  })

  async function mount(t) {
    const threads = [
      { id: "a", title: "Notes", status: "running", revision: 3 },
      { id: "b", title: "Report May", status: "pending", revision: 1 },
      { id: "c", title: "Report June", status: "waiting_for_user", revision: 2 },
      { id: "d", title: "Slides", status: "failed", revision: 8 },
      { id: "e", title: "New thread" },
    ]
    RFB.clients.length = 0
    window.innerWidth = 1024
    window.innerHeight = 768
    const list = t.mock.method(api, "threads", async () => ({ threads: [...threads] }))
    t.mock.method(api, "history", async () => ({ turns: [] }))
    t.mock.method(api, "myUsage", async () => ({ windows: [] }))
    t.mock.method(api, "files", async () => ({ entries: [] }))
    t.mock.method(api, "sandbox", async () => config.sandbox)
    const app = createRoot(find("#root"))
    t.after(async () => {
      await act(async () => app.unmount())
      await settle()
      assert.equal(sockets.size, 0)
    })
    await act(async () => app.render(createElement(AppShell, { config })))
    return { threads, list }
  }

  await t.test("Files and Desktop are independent and preserve the draft and PiP", async t => {
    await mount(t)
    const draft = byName("Message")
    await input(draft, "keep me")
    byName("Files").focus()
    await press(byName("Files"))
    assert.ok(find('[data-slot="sheet-content"]').contains(byName("File location")))
    assert.equal(RFB.clients.length, 0)
    await key(document.activeElement, "k", { ctrlKey: true })
    assert.equal(byName("Filter chats"), null)
    await key(document.activeElement, "Escape")
    assert.equal(byName("File location"), null)
    await settle()
    assert.equal(document.activeElement, byName("Files"))
    await press(byName("Desktop"))
    const client = RFB.clients[0]
    await act(async () => client.connect())
    assert.ok(find('[role="dialog"]').contains(client.canvas))
    assert.equal(client.viewOnly, false)
    assert.equal(byName("Take Control"), null)
    assert.equal(byName("Copilot"), null)
    const command = byName("Live command")
    await act(async () => command.focus())
    await input(command, "打开浏览器")
    await act(async () => command.blur())
    assert.equal(find('[data-slot="iridescent-viewport"]').dataset.phase, "ready")
    await press(byName("Chat"))
    const panel = byName("Copilot")
    assert.equal(panel.querySelector("textarea").value, "keep me")
    assert.equal(document.querySelectorAll('[data-slot="iridescent-frame"]').length, 1)
    await input(panel.querySelector("textarea"), "shared")
    assert.equal(draft.value, "shared")
    assert.equal(find('[data-slot="iridescent-viewport"]').dataset.phase, "typing")
    assert.equal(find('[data-slot="iridescent-frame"]').dataset.phase, "typing")
    assert.equal(command.value, "打开浏览器")
    await input(panel.querySelector("textarea"), "keep me")
    await press(byName("Chat"))
    assert.equal(byName("Copilot"), null)
    await key(document.activeElement, "k", { metaKey: true })
    assert.equal(byName("Filter chats"), null)
    await press(byName("PiP"))
    assert.ok(byName("Desktop live"))
    await press(byName("Files"))
    assert.ok(byName("Desktop preview").contains(client.canvas))
    assert.ok(byName("File location"))
    await key(document.activeElement, "Escape")
    await press(byName("Desktop"))
    assert.equal(RFB.clients.length, 1)
    assert.ok(find('[role="dialog"]').contains(client.canvas))
    await press(byName("Exit desktop"))
    assert.equal(client.disconnects, 1)
    assert.equal(byName("Message"), draft)
    assert.equal(draft.value, "keep me")
  })

  await t.test("PiP clamps pointer drags, arrow movement, and mobile viewport changes", async t => {
    await mount(t)
    await press(byName("Desktop"))
    await press(byName("PiP"))
    const pip = byName("Desktop preview")
    const handle = byName("Move desktop preview")
    const pixels = prop => parseFloat(pip.style[prop])
    assert.equal(pixels("width"), 320)
    assert.equal(pixels("height"), 180)
    const left = pixels("left")
    await key(handle, "ArrowLeft")
    assert.equal(pixels("left"), left - 10)
    const capture = handle.setPointerCapture = t.mock.fn()
    const pointer = (type, clientX, clientY) => act(async () => {
      handle.dispatchEvent(new PointerEvent(type, { bubbles: true, pointerId: 4, clientX, clientY }))
    })
    await pointer("pointerdown", left, 70)
    assert.deepEqual(capture.mock.calls[0].arguments, [4])
    await pointer("pointermove", -30, -100)
    assert.equal(pixels("left"), 0)
    assert.equal(pixels("top"), 0)
    await pointer("pointermove", 5000, 5000)
    await pointer("pointerup", 5000, 5000)
    await key(handle, "ArrowRight")
    assert.equal(pixels("left"), 704)
    assert.equal(pixels("top"), 588)
    window.innerWidth = 360
    window.innerHeight = 540
    await act(async () => window.dispatchEvent(new Event("resize")))
    assert.ok(pixels("width") < 320)
    assert.ok(pixels("left") + pixels("width") <= 360)
    assert.ok(pixels("top") + pixels("height") <= 540)
    await press(byName("Close desktop"))
    assert.equal(RFB.clients[0].disconnects, 1)
  })

  await t.test("Cmd/Ctrl+K filters, wraps navigation, switches chats and respects dialog focus", async t => {
    await mount(t)
    const draft = byName("Message")
    draft.focus()
    await key(draft, "k", { metaKey: true })
    const search = byName("Filter chats")
    assert.equal(document.activeElement, search)
    await key(search, ",", { ctrlKey: true })
    assert.equal(byName("Close settings"), null)
    await input(search, "unmatched")
    assert.ok(find('[role="dialog"]').textContent.includes("No matching chats"))
    await key(search, "Enter")
    await key(search, "Escape")
    await settle()
    assert.equal(document.activeElement, draft)
    await key(draft, "k", { ctrlKey: true })
    const filter = byName("Filter chats")
    await input(filter, "repoRT")
    assert.equal(document.querySelectorAll('[role="option"]').length, 2)
    const selected = () => find('[role="option"][aria-selected=true]').textContent
    await key(filter, "ArrowUp")
    assert.equal(selected(), "Report June")
    await key(filter, "ArrowDown")
    assert.equal(selected(), "Report May")
    await key(filter, "Enter")
    assert.equal(byName("Filter chats"), null)
    assert.equal(action("Report May").getAttribute("aria-current"), "true")
    await press(byName("Search chats"))
    assert.ok(byName("Filter chats"))
  })

  await t.test("a second unknown chat during a refresh gets a fresh list without losing live revisions", async t => {
    const { list, threads } = await mount(t)
    const pending = Promise.withResolvers()
    list.mock.mockImplementationOnce(() => pending.promise)
    threads.push({ id: "f", title: "First" })
    await send("f", 2, "pending")
    const snapshot = [...threads]
    threads.push({ id: "g", title: "Second" })
    await send("g", 3, "running")
    await send("a", 6, "failed")
    await act(async () => pending.resolve({ threads: snapshot }))
    assert.equal(list.mock.callCount(), 3)
    assert.ok(action("First").querySelector('[aria-label="Pending"]'))
    assert.ok(action("Second").querySelector('[aria-label="Running"]'))
    assert.ok(action("Notes").querySelector('[aria-label="Failed"]'))
  })

  await t.test("sidebar ignores stale activity and snapshots, reconciles unknown IDs and first titles", async t => {
    const { list, threads } = await mount(t)
    assert.ok(action("Notes").contains(byName("Running")))
    assert.ok(action("Report May").contains(byName("Pending")))
    assert.ok(action("Report June").contains(byName("Waiting for you")))
    assert.ok(action("Slides").contains(byName("Failed")))
    await send("a", 4, "failed")
    await send("a", 3, "running")
    assert.ok(action("Notes").querySelector('[aria-label="Failed"]'))
    await send("a", 4, "waiting_for_user")
    assert.ok(action("Notes").querySelector('[aria-label="Waiting for you"]'))
    await send("a", 5, "succeeded")
    assert.equal(action("Notes").querySelector('[role="img"]'), null)
    assert.equal(list.mock.callCount(), 1)
    threads.push({ id: "f", title: "Other device", revision: 1 })
    await send("f", 2, "pending")
    assert.ok(action("Other device").querySelector('[aria-label="Pending"]'))
    assert.equal(action("Notes").querySelector('[role="img"]'), null)
    threads[4] = { ...threads[4], title: "Draft review" }
    await send("e", 1, "running")
    assert.ok(action("Draft review").querySelector('[aria-label="Running"]'))
    assert.equal(list.mock.callCount(), 3)
  })
})
