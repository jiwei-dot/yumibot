import assert from "node:assert/strict"
import test from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { fileURLToPath } from "node:url"
import { act, createElement, Profiler, StrictMode } from "react"
import { mounted } from "./mounted.mjs"

test("mounted cloud computer", async t => {
  const { createRoot, server, find, byName, action, press, key } = await mounted(t, {
    "@novnc/novnc": fileURLToPath(new URL("./fake-rfb.mjs", import.meta.url)),
  })
  const { default: RFB } = await server.ssrLoadModule("/tests/fake-rfb.mjs")
  const { api } = await server.ssrLoadModule("/src/api/client.ts")
  const { DesktopWorkspace } = await server.ssrLoadModule("/src/components/sandbox/DesktopWorkspace.tsx")
  const { FilesDrawer } = await server.ssrLoadModule("/src/components/sandbox/FilesDrawer.tsx")
  const { useWorkspace } = await server.ssrLoadModule("/src/components/sandbox/useWorkspace.ts")
  const { WorkspaceBridgeContext } = await server.ssrLoadModule("/src/components/layout/WorkspaceBridge.tsx")
  const stage = () => find('[data-slot="desktop-stage"]')
  const dialog = () => find('[data-slot="dialog-content"]')
  const item = text => [...document.querySelectorAll('[role="menuitem"]')].find(el => el.textContent.trim() === text)
  const settleFocus = () => act(async () => { await delay(10) })
  const connect = client => act(async () => client.connect())
  const frozenImage = () => stage().querySelector('img[src^="data:image/"]')
  const curtain = () => stage().querySelector('[role="status"].inset-0.bg-muted')
  const jpeg = "data:image/jpeg;base64,/9j/2Q=="
  t.mock.method(window.HTMLCanvasElement.prototype, "toDataURL", () => null)

  await t.test("VNC ignores passive pointermove and yields only on deliberate desktop input", async t => {
    const { VncCanvas } = await server.ssrLoadModule("/src/components/sandbox/VncCanvas.tsx")
    const app = createRoot(find("#root"))
    t.after(() => act(async () => app.unmount()))
    const onHumanInput = t.mock.fn()
    const render = interactive => act(async () => app.render(
      createElement(VncCanvas, { running: true, vnc: { connection: "connected", interactive }, onHumanInput })))
    await render(true)
    const host = find('[data-slot="vnc-canvas"]')
    await act(async () => {
      host.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, clientX: 10, clientY: 10 }))
      host.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, clientX: 250, clientY: 250 }))
      assert.equal(onHumanInput.mock.callCount(), 0)
      host.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }))
      assert.equal(onHumanInput.mock.callCount(), 1)
    })
    await render(false)
    await act(async () => host.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true })))
    assert.equal(onHumanInput.mock.callCount(), 1)
  })

  await t.test("a connected read-only desktop offers an unlock button outside the inert canvas", async t => {
    const { VncCanvas } = await server.ssrLoadModule("/src/components/sandbox/VncCanvas.tsx")
    const app = createRoot(find("#root"))
    t.after(() => act(async () => app.unmount()))
    const control = t.mock.fn()
    const render = (interactive, busy) => act(async () => app.render(
      createElement(VncCanvas, { running: true, busy, vnc: { connection: "connected", interactive, control } })))
    await render(false)
    assert.match(stage().textContent, /只读模式/)
    const unlock = action("解锁操作")
    assert.ok(unlock)
    assert.equal(unlock.closest("[inert]"), null)
    await press(unlock)
    assert.deepEqual(control.mock.calls.map(call => call.arguments), [[true]])
    await render(true)
    assert.equal(action("解锁操作"), undefined)
    await render(false, "reset")
    assert.equal(action("解锁操作"), undefined)
  })

  async function mount(t, state = "running", surface = "desktop") {
    RFB.clients.length = 0
    const sandbox = { id: "test", state }
    t.mock.method(api, "sandbox", async () => ({ ...sandbox }))
    const folders = { ".": "docs", docs: "reports", "docs/reports": "drafts" }
    const files = t.mock.method(api, "files", async path => ({
      path, entries: [{ name: folders[path] ?? "archive", is_dir: true }, { name: "notes.txt", size_bytes: 1024 }],
    }))
    let control
    function Harness() {
      const { workspace, bridge, drawer } = useWorkspace()
      control = bridge
      return createElement(WorkspaceBridgeContext.Provider, { value: bridge },
        createElement(DesktopWorkspace, { ...workspace, initial: sandbox, onRunningChange() {} }),
        createElement(FilesDrawer, drawer))
    }
    const app = createRoot(find("#root"))
    t.after(async () => { await act(async () => app.unmount()); await settleFocus() })
    await act(async () => app.render(createElement(StrictMode, null, createElement(Harness))))
    assert.equal(RFB.clients.length, 0)
    await act(async () => surface === "files" ? control.openFiles() : control.openDesktop())
    return { client: RFB.clients[0], files, bridge: () => control, sandbox }
  }

  await t.test("Theater and PiP share one screen, control and resize end before minimization or Exit", async t => {
    const { client, files, bridge } = await mount(t)
    assert.equal(files.mock.callCount(), 0)
    assert.equal(bridge().copilotHost, null)
    await press(byName("Chat"))
    assert.ok(dialog().contains(bridge().copilotHost))
    assert.equal(stage().textContent, "Connecting…")
    assert.equal(client.url, "wss://example.org/api/sandbox/vnc")
    assert.equal(client.scaleViewport, true)
    assert.equal(client.resizeSession, false)
    assert.equal(client.background, "transparent")
    assert.equal(client.viewOnly, true)
    assert.ok(byName("View Only").disabled)
    await connect(client)
    assert.equal(client.viewOnly, false)
    assert.equal(client.resizeSession, true)
    assert.equal(document.activeElement, client.canvas)
    await press(byName("View Only"))
    assert.deepEqual(client.changes.slice(-2), [["resizeSession", false], ["viewOnly", true]])
    await press(byName("View Only"))
    const host = client.screen.parentElement
    await press(byName("PiP"))
    await settleFocus()
    assert.equal(dialog(), null)
    assert.equal(bridge().copilotHost, null)
    assert.equal(host.childElementCount, 0)
    assert.ok(byName("Desktop preview").contains(client.screen))
    assert.equal(client.viewOnly, true)
    assert.equal(client.resizeSession, false)
    await press(byName("Expand desktop"))
    await settleFocus()
    assert.equal(bridge().desktopMode, "theater")
    assert.ok(dialog().contains(client.canvas))
    assert.equal(client.disconnects, 0)
    assert.equal(RFB.clients.length, 1)
    assert.equal(client.viewOnly, false)
    await act(async () => bridge().takeOver("turn-1"))
    assert.equal(client.resizeSession, true)
    await act(async () => bridge().releaseControl())
    assert.equal(client.resizeSession, false)
    await press(byName("Exit desktop"))
    assert.equal(bridge().desktopMode, "closed")
    assert.equal(client.disconnects, 1)
    assert.equal(client.canvas.parentElement, null)
  })

  await t.test("unlock restores desktop input after release or PiP and stays out of region selection", async t => {
    const { client, bridge } = await mount(t)
    await connect(client)
    await press(byName("Snip"))
    assert.equal(action("解锁操作"), undefined)
    await press(action("Cancel"))
    await act(async () => bridge().releaseControl())
    assert.equal(client.viewOnly, true)
    await press(action("解锁操作"))
    assert.equal(client.viewOnly, false)
    assert.equal(action("解锁操作"), undefined)
    await press(byName("PiP"))
    await settleFocus()
    assert.equal(client.viewOnly, true)
    await press(action("解锁操作"))
    assert.equal(bridge().desktopMode, "theater")
    assert.equal(client.viewOnly, false)
    assert.equal(RFB.clients.length, 1)
  })

  await t.test("Computer actions groups available voiceprint controls above reset and disables them during enrollment", async t => {
    const { DesktopDock } = await server.ssrLoadModule("/src/components/sandbox/DesktopDock.tsx")
    const app = createRoot(find("#root"))
    t.after(() => act(async () => app.unmount()))
    async function menu(state) {
      const voiceprint = state && { state }
      await act(async () => app.render(createElement(DesktopDock, { vnc: {}, voiceprint })))
      if (!find('[role="menu"]')) await key(byName("Computer actions"), "Enter")
      return [...find('[role="menu"]').querySelectorAll('[role="menuitem"],[role="separator"]')].map(el => el.textContent.trim())
    }
    assert.deepEqual(await menu(), ["Reset computer"])
    assert.deepEqual(await menu({ available: false }), ["Reset computer"])
    assert.deepEqual(await menu({ available: true }), ["设置「只听我说话」", "", "Reset computer"])
    const state = { available: true, enrolled: true, enabled: true }
    assert.deepEqual(await menu(state), ["只听我说话：已开启", "重新录制声纹", "清除声纹", "", "Reset computer"])
    await menu({ ...state, enabled: false, enrolling: true })
    for (const label of ["只听我说话：已关闭", "重新录制声纹", "清除声纹"]) {
      assert.equal(item(label).getAttribute("aria-disabled"), "true")
    }
    assert.equal(item("Reset computer").hasAttribute("aria-disabled"), false)
  })

  await t.test("reset confirms, restores menu focus, and drops VNC before resetting", async t => {
    const { client } = await mount(t)
    client.canvas.toDataURL = () => jpeg
    await connect(client)
    await press(byName("Reconnect"))
    assert.equal(client.viewOnly, true)
    assert.equal(client.disconnects, 1)
    assert.equal(RFB.clients.length, 2)
    assert.equal(frozenImage().src, jpeg)
    const pending = Promise.withResolvers()
    const reset = t.mock.method(api, "reset", () => {
      assert.equal(RFB.clients[1].disconnects, 1)
      return pending.promise
    })
    await key(byName("Computer actions"), "Enter")
    await press(item("Reset computer"))
    await settleFocus()
    assert.equal(find('[role="menu"]'), null)
    assert.match(document.body.textContent, /Files saved in Workspace are kept/)
    assert.equal(reset.mock.callCount(), 0)
    await press(action("Cancel"))
    await settleFocus()
    assert.equal(document.activeElement, byName("Computer actions"))
    await key(byName("Computer actions"), "Enter")
    await press(item("Reset computer"))
    await press(action("Reset"))
    assert.equal(reset.mock.callCount(), 1)
    assert.equal(curtain().textContent, "Resetting…")
    assert.equal(frozenImage(), null)
    await act(async () => pending.resolve())
    assert.equal(curtain().textContent, "Connecting…")
    assert.equal(frozenImage(), null)
    assert.equal(RFB.clients.length, 3)
  })

  await t.test("a lost desktop stays visible through Reconnect and failed retries until connected", async t => {
    const { client } = await mount(t)
    assert.equal(curtain().textContent, "Connecting…")
    client.canvas.toDataURL = t.mock.fn(() => jpeg)
    await connect(client)
    await act(async () => client.disconnect())
    assert.deepEqual(client.canvas.toDataURL.mock.calls.at(-1).arguments, ["image/jpeg", 0.8])
    assert.equal(frozenImage().src, jpeg)
    assert.ok(frozenImage().classList.contains("object-contain"))
    assert.equal(curtain(), null)
    const retry = stage().querySelector('[role="status"] button')
    assert.equal(retry.textContent.trim(), "Reconnect")
    await press(retry)
    assert.equal(RFB.clients.length, 2)
    assert.equal(frozenImage().src, jpeg)
    assert.equal(curtain(), null)
    assert.equal(stage().textContent, "正在重连…")
    await act(async () => RFB.clients[1].disconnect())
    assert.equal(frozenImage().src, jpeg)
    await press(action("Reconnect"))
    await connect(RFB.clients[2])
    assert.equal(frozenImage(), null)
    assert.equal(stage().querySelector('[role="status"]'), null)
    assert.ok(stage().contains(RFB.clients[2].canvas))
  })

  await t.test("visible snapshots survive a cleared canvas and are forgotten on exit", async t => {
    const { client, bridge } = await mount(t)
    const interval = window.setInterval.bind(window)
    let sample
    t.mock.method(window, "setInterval", (callback, ms, ...args) => {
      if (ms !== 2000) return interval(callback, ms, ...args)
      sample = callback
      return 54321
    })
    const clear = t.mock.method(window, "clearInterval")
    client.canvas.toDataURL = t.mock.fn(() => jpeg)
    await connect(client)
    const visibility = t.mock.getter(document, "visibilityState", () => "hidden")
    sample()
    assert.equal(client.canvas.toDataURL.mock.callCount(), 0)
    visibility.mock.restore()
    sample()
    client.canvas.width = 0
    sample()
    await act(async () => client.disconnect())
    assert.equal(client.canvas.toDataURL.mock.callCount(), 1)
    assert.ok(clear.mock.calls.some(call => call.arguments[0] === 54321))
    assert.equal(frozenImage().src, jpeg)
    await press(byName("Exit desktop"))
    await act(async () => bridge().openDesktop())
    assert.equal(frozenImage(), null)
    assert.equal(curtain().textContent, "Connecting…")
  })

  await t.test("sleep and busy states cover even a supplied frozen desktop", async t => {
    const { VncCanvas } = await server.ssrLoadModule("/src/components/sandbox/VncCanvas.tsx")
    const app = createRoot(find("#root"))
    t.after(() => act(async () => app.unmount()))
    const vnc = { connection: "disconnected", frozenFrame: jpeg }
    for (const [running, busy, label] of [[false, undefined, "Wake"], [false, "wake", "Waking…"], [true, "reset", "Resetting…"]]) {
      await act(async () => app.render(createElement(VncCanvas, { vnc, running, busy })))
      assert.equal(curtain().textContent.trim(), label)
      assert.equal(frozenImage(), null)
    }
  })

  await t.test("disconnect releases control, visibility retries, and Escape disconnects", async t => {
    const { client } = await mount(t)
    client.canvas.toDataURL = () => { throw new Error("Tainted canvas") }
    await connect(client)
    await act(async () => client.disconnect())
    assert.equal(client.viewOnly, true)
    assert.equal(client.resizeSession, false)
    assert.match(curtain().textContent, /Desktop disconnected/)
    assert.equal(frozenImage(), null)
    await act(async () => document.dispatchEvent(new Event("visibilitychange")))
    assert.equal(RFB.clients.length, 2)
    await connect(RFB.clients[1])
    assert.equal(RFB.clients[1].viewOnly, false)
    await key(document.activeElement, "Escape")
    assert.equal(dialog(), null)
    assert.equal(RFB.clients[1].disconnects, 1)
  })

  function captureRetries(t) {
    const timers = new Map()
    const schedule = window.setTimeout.bind(window)
    const clear = window.clearTimeout.bind(window)
    t.mock.method(window, "setTimeout", (callback, ms, ...args) => {
      if (ms < 1000 || !ms) return schedule(callback, ms, ...args)
      timers.set(ms, callback)
      return ms
    })
    t.mock.method(window, "clearTimeout", id => {
      if (!timers.delete(id)) clear(id)
    })
    return timers
  }

  await t.test("VNC retries through a long outage, caps at 10s and resets after recovery", async t => {
    const { client } = await mount(t)
    await connect(client)
    const timers = captureRetries(t)
    for (const delay of [1000, 2000, 4000, 8000, 10000, 10000, 10000]) {
      const previous = RFB.clients.at(-1)
      await act(async () => previous.disconnect())
      assert.deepEqual([...timers.keys()], [delay])
      await act(async () => timers.get(delay)())
      assert.notEqual(RFB.clients.at(-1), previous)
      assert.equal(RFB.clients.at(-1).screen, client.screen)
    }
    const recovered = RFB.clients.at(-1)
    await connect(recovered)
    assert.equal(recovered.viewOnly, false)
    assert.equal(byName("Live command").disabled, false)
    assert.equal(timers.size, 0)
    await act(async () => recovered.disconnect())
    assert.deepEqual([...timers.keys()], [1000])
    await press(byName("Exit desktop"))
    assert.equal(timers.size, 0)
  })

  await t.test("going online immediately replaces a pending VNC retry", async t => {
    const { client } = await mount(t)
    await connect(client)
    const timers = captureRetries(t)
    await act(async () => client.disconnect())
    assert.deepEqual([...timers.keys()], [1000])
    await act(async () => window.dispatchEvent(new Event("online")))
    assert.equal(RFB.clients.length, 2)
    assert.equal(timers.size, 0)
    await connect(RFB.clients[1])
    assert.equal(RFB.clients[1].viewOnly, false)
  })

  await t.test("files alone open no VNC, deep paths and refresh keep the selected folder", async t => {
    const { files } = await mount(t, "running", "files")
    assert.equal(stage(), null)
    for (const folder of ["docs", "reports", "drafts"]) await press(action(folder))
    assert.equal(byName("File location").title, "Workspace/docs/reports/drafts")
    await key(byName("Parent folders"), "Enter")
    await press(item("docs"))
    assert.equal(byName("File location").title, "Workspace/docs")
    assert.equal(byName("Download notes.txt").getAttribute("href"), "/api/sandbox/download?path=docs%2Fnotes.txt")
    const before = files.mock.callCount()
    await press(byName("Refresh files"))
    assert.equal(files.mock.callCount(), before + 1)
    assert.equal(files.mock.calls.at(-1).arguments[0], "docs")
    await press(action("Workspace"))
    assert.equal(files.mock.calls.at(-1).arguments[0], ".")
    assert.equal(RFB.clients.length, 0)
  })

  for (const state of ["paused", "stopped"]) await t.test(state + " desktops offer Wake", async t => {
    const { sandbox } = await mount(t, state)
    const wake = t.mock.method(api, "wake", async () => { sandbox.state = "running" })
    const frame = stage()
    assert.equal(RFB.clients.length, 0)
    assert.match(find("header").textContent, new RegExp(state))
    assert.ok(byName("Reconnect").disabled)
    await press(action("Wake"))
    assert.equal(wake.mock.callCount(), 1)
    assert.equal(stage(), frame)
    assert.equal(frame.textContent, "Connecting…")
    assert.equal(RFB.clients.length, 1)
  })
})
