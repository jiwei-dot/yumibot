import assert from "node:assert/strict"
import test from "node:test"
import { fileURLToPath } from "node:url"
import { act, createElement } from "react"
import { mounted } from "./mounted.mjs"

const rect = { left: 50, top: 100, width: 800, height: 450 }
const canvas = { width: 1920, height: 1080, getBoundingClientRect: () => rect }

test("region snip", async t => {
  const { createRoot, server, find, byName, press, key, window } = await mounted(t, {
    "@novnc/novnc": fileURLToPath(new URL("./fake-rfb.mjs", import.meta.url)),
  })
  const { crop } = await server.ssrLoadModule("/src/components/sandbox/snipCrop.ts")
  window.devicePixelRatio = 3

  await t.test("maps letterboxed CSS coordinates to backing pixels, including reverse drags", () => {
    const a = { x: 150, y: 150 }
    const b = { x: 350, y: 250 }
    const expected = { x: 240, y: 120, width: 480, height: 240 }
    assert.deepEqual(crop(canvas, a, b), expected)
    assert.deepEqual(crop(canvas, b, a), expected)
  })

  await t.test("clips all edges and rejects empty, invalid and offscreen regions", () => {
    assert.deepEqual(crop(canvas, { x: 1000, y: 800 }, { x: 0, y: 0 }),
      { x: 0, y: 0, width: 1920, height: 1080 })
    assert.deepEqual(crop(canvas, { x: 800, y: 500 }, { x: 900, y: 600 }),
      { x: 1800, y: 960, width: 120, height: 120 })
    for (const point of [{ x: 250, y: 100 }, { x: 50, y: 250 }, { x: NaN, y: 200 }, { x: 20, y: 30 }]) {
      assert.equal(crop(canvas, { x: 50, y: 100 }, point), null)
    }
    assert.equal(crop({ ...canvas, width: 0 }, { x: 60, y: 110 }, { x: 80, y: 130 }), null)
  })

  await t.test("mounted snip overlay", async t => {
    const { default: RFB } = await server.ssrLoadModule("/tests/fake-rfb.mjs")
    const { api } = await server.ssrLoadModule("/src/api/client.ts")
    const { DesktopWorkspace } = await server.ssrLoadModule("/src/components/sandbox/DesktopWorkspace.tsx")
    const { useWorkspace } = await server.ssrLoadModule("/src/components/sandbox/useWorkspace.ts")
    const initial = { state: "running" }
    t.mock.method(api, "sandbox", async () => initial)
    const drawImage = t.mock.fn()
    t.mock.method(window.HTMLCanvasElement.prototype, "getContext", () => ({ drawImage }))
    t.mock.method(window.HTMLCanvasElement.prototype, "toBlob", (done, type) => done(new Blob(["data"], { type })))
    const capture = window.HTMLElement.prototype.setPointerCapture = t.mock.fn()
    const overlay = () => byName("Select desktop region")
    const pointer = (type, clientX, clientY) => act(async () => {
      overlay().dispatchEvent(new PointerEvent(type, { bubbles: true, pointerId: 5, clientX, clientY }))
    })
    const received = []
    let bridge
    function Harness() {
      const state = useWorkspace()
      bridge = state.bridge
      return createElement(DesktopWorkspace, { ...state.workspace, initial, onRunningChange() {} })
    }
    const app = createRoot(find("#root"))
    t.after(() => act(async () => app.unmount()))
    await act(async () => app.render(createElement(Harness)))
    const unregister = bridge.registerSnip(file => received.push(file))
    await act(async () => bridge.takeOver("turn"))
    const client = RFB.clients[0]
    Object.assign(client.canvas, canvas)
    await act(async () => client.connect())
    assert.equal(client.resizeSession, true)

    await t.test("Snip releases control, Escape and pointercancel abort without leaving Theater", async () => {
      const host = () => find('[data-slot="iridescent-frame"]')
      assert.equal(host().parentElement.hidden, false)
      await press(byName("Snip"))
      assert.equal(host().parentElement.hidden, true)
      assert.equal(client.viewOnly, true)
      assert.equal(client.resizeSession, false)
      await pointer("pointerdown", 120, 150)
      await key(document.activeElement, "Escape")
      assert.equal(overlay(), null)
      assert.equal(host().parentElement.hidden, false)
      assert.equal(bridge.desktopMode, "theater")
      assert.equal(client.viewOnly, false)
      assert.equal(bridge.copilotHost, null)
      await press(byName("Snip"))
      await pointer("pointerdown", 100, 200)
      await pointer("pointercancel", 300, 400)
      assert.equal(overlay(), null)
      assert.equal(received.length, 0)
      assert.equal(client.disconnects, 0)
    })

    await t.test("invalid drag permits retry, shows clipped dimensions, sends a single PNG", async () => {
      await press(byName("Snip"))
      await pointer("pointerdown", 10, 20)
      await pointer("pointerup", 20, 30)
      assert.equal(received.length, 0)
      assert.match(overlay().textContent, /Select part/)
      await pointer("pointerdown", 350, 250)
      assert.deepEqual(capture.mock.calls.at(-1).arguments, [5])
      await pointer("pointermove", 150, 150)
      assert.match(overlay().textContent, /480 × 240 px/)
      await pointer("pointerup", 150, 150)
      assert.equal(overlay(), null)
      assert.ok(find('[role="dialog"]'))
      assert.equal(drawImage.mock.callCount(), 1)
      assert.deepEqual(drawImage.mock.calls[0].arguments, [client.canvas, 240, 120, 480, 240, 0, 0, 480, 240])
      assert.equal(received.length, 1)
      assert.ok(received[0] instanceof File)
      assert.equal(received[0].type, "image/png")
      assert.match(received[0].name, /^desktop-\d+\.png$/)
      assert.equal(client.viewOnly, false)
      assert.equal(client.resizeSession, true)
      assert.equal(byName("Chat").getAttribute("aria-expanded"), "true")
      assert.ok(bridge.copilotHost)
    })

    await t.test("a pending PNG cannot be attached to a newly selected chat", async () => {
      let finish
      window.HTMLCanvasElement.prototype.toBlob.mock.mockImplementationOnce(done => { finish = done })
      await press(byName("Snip"))
      await pointer("pointerdown", 150, 150)
      await pointer("pointerup", 350, 250)
      unregister()
      const next = t.mock.fn()
      bridge.registerSnip(next)
      await act(async () => finish(new Blob(["data"])))
      assert.equal(next.mock.callCount(), 0)
      assert.equal(received.length, 1)
    })
  })
})
