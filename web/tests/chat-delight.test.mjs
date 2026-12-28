import assert from "node:assert/strict"
import test from "node:test"
import { act, createElement } from "react"
import { mounted } from "./mounted.mjs"

const config = {
  user: { id: "alice", role: "user" },
  policy: { allow_model_selection: true, show_execution_details: true },
  model_catalog: [
    { engine: "codex", name: "Codex", models: [{ id: "base", name: "Original" }] },
    { engine: "claude", name: "Claude", models: [
      { id: "one", name: "First" }, { id: "two", name: "Second" }, { id: "hidden", name: "Hidden", hidden: true },
    ] },
    { engine: "grok", name: "Unavailable", available: false, models: [{ id: "off", name: "Offline" }] },
    { engine: "dsh", name: "Empty", models: [] },
  ],
}
const root = { turn_id: "root", thread_id: "chat", engine: "codex", prompt: "Do it", status: "succeeded" }
const status = data => ({ kind: "status", turn_id: "root", sequence: 2, status: "succeeded", ...data })
const handoff = { reason: "Sign in", instruction: "Complete login in the browser.", open_desktop: true }
const waiting = { ...root, status: "waiting_for_user", events: [status({ status: "waiting_for_user", handoff })] }

test("chat and Theater share one conversation", async t => {
  const { window, server, createRoot, find, byName, action, input, press, key } = await mounted(t)
  const { ChatThread } = await server.ssrLoadModule("/src/components/chat/ChatThread.tsx")
  const { WorkspaceBridgeContext, defaultWorkspaceBridge } = await server.ssrLoadModule("/src/components/layout/WorkspaceBridge.tsx")
  const { api } = await server.ssrLoadModule("/src/api/client.ts")
  await server.ssrLoadModule("/src/components/chat/MarkdownAnswer.tsx")
  const file = (name, type = "image/png") => new window.File(["test"], name, { type })
  const paste = async (node, clipboardData) => {
    const event = new window.Event("paste", { bubbles: true, cancelable: true })
    Object.defineProperty(event, "clipboardData", { value: clipboardData })
    await act(async () => { node.dispatchEvent(event) })
    return event.defaultPrevented
  }

  async function mount(t, turns = [], options = {}) {
    const app = createRoot(find("#root"))
    const host = document.body.appendChild(document.createElement("div"))
    const sockets = []
    t.mock.method(globalThis, "WebSocket", class {
      constructor() { sockets.push(this) }
      close() {}
    })
    const history = t.mock.method(api, "history", async () => ({ turns }))
    const send = t.mock.method(api, "send", async (_, input) => {
      const turn = { ...input, turn_id: "reply", status: "succeeded" }
      turns.push(turn)
      return { turn }
    })
    const upload = t.mock.method(api, "upload", async (_, file) => ({
      attachment_id: "id-" + file.name, name: file.name, size_bytes: file.size,
    }))
    const quota = t.mock.method(api, "myUsage", async () => ({}))
    let snip
    const bridge = {
      ...defaultWorkspaceBridge, takeOver: t.mock.fn(), releaseControl: t.mock.fn(), reportActivity: t.mock.fn(),
      registerSnip: receive => { snip = receive; return () => { snip = undefined } },
    }
    const render = (theater, settings = config) => act(async () => app.render(
      createElement(WorkspaceBridgeContext.Provider, { value: { ...bridge, copilotHost: theater ? host : null } },
        createElement(ChatThread, { id: "chat", config: settings, openUsage() {} })),
    ))
    const frame = data => act(async () => sockets.at(-1).onmessage({ data: JSON.stringify(data) }))
    t.after(async () => {
      await act(async () => app.unmount())
      assert.equal(snip, undefined)
      host.remove()
    })
    if (options.pending) history.mock.mockImplementationOnce(() => options.pending.promise)
    await render(options.theater, options.config)
    return { render, host, sockets, frame, history, send, upload, quota, bridge, snip: f => act(async () => snip(f)) }
  }

  const phase = host => host.querySelector('[data-slot="iridescent-frame"]').dataset.phase
  const tick = (t, ms) => act(async () => t.mock.timers.tick(ms))

  await t.test("completed history stays quiet, focus listens, continued input postpones settling and blur clears it", async t => {
    t.mock.timers.enable({ apis: ["setTimeout"] })
    const { host } = await mount(t, [root], { theater: true })
    const text = host.querySelector("textarea")
    assert.equal(phase(host), "ready")
    assert.equal(host.querySelector('[role="status"]').textContent, "Ready")
    assert.equal(host.querySelector(".shimmer"), null)
    await act(async () => text.focus())
    assert.equal(phase(host), "focused")
    await input(text, "a")
    assert.equal(phase(host), "typing")
    await tick(t, 500)
    await input(text, "ab")
    await tick(t, 649)
    assert.equal(phase(host), "typing")
    await tick(t, 1)
    assert.equal(phase(host), "composing")
    await input(text, "")
    await tick(t, 650)
    assert.equal(phase(host), "focused")
    await paste(text, { files: [file("note.txt", "text/plain")] })
    assert.equal(phase(host), "typing")
    await tick(t, 650)
    assert.equal(phase(host), "composing")
    await input(text, "unsent")
    await act(async () => text.blur())
    await tick(t, 650)
    assert.equal(phase(host), "ready")
  })

  await t.test("Enter launches once across optimistic replacement, and Done expires once despite replay", async t => {
    t.mock.timers.enable({ apis: ["setTimeout"] })
    const { host, frame, send, history } = await mount(t, [], { theater: true })
    const text = host.querySelector("textarea")
    const post = Promise.withResolvers()
    send.mock.mockImplementationOnce(() => post.promise)
    await input(text, root.prompt)
    await key(text, "Enter")
    assert.equal(phase(host), "launching")
    await tick(t, 350)
    const turn = { ...root, status: "pending" }
    history.mock.mockImplementation(async () => ({ turns: [turn] }))
    await act(async () => post.resolve({ turn }))
    await frame({ ...root, status: "running" })
    await tick(t, 229)
    assert.equal(phase(host), "launching")
    await tick(t, 1)
    assert.equal(phase(host), "working")
    assert.equal(host.querySelector(".shimmer").textContent, "Working…")
    await frame(root)
    assert.equal(phase(host), "completing")
    assert.equal(host.querySelector('[role="status"]').textContent, "Done")
    await tick(t, 1200)
    await frame(root)
    await tick(t, 999)
    assert.equal(phase(host), "completing")
    await tick(t, 1)
    assert.equal(phase(host), "ready")
    await frame(root)
    assert.equal(phase(host), "ready")
  })

  await t.test("Done uses only the completed turn's first answer line and skips code fences", async t => {
    const { host, frame } = await mount(t, [root], { theater: true })
    const label = host.querySelector('[role="status"]')
    const complete = async (turn_id, ...parts) => {
      await frame({ ...root, turn_id, status: "running" })
      await frame({ ...root, turn_id, events: parts.map((text, sequence) => ({ kind: "answer", turn_id, sequence, text })) })
      assert.equal(phase(host), "completing")
    }
    await complete("summary", "\n## **Report", " ready**\r\nDetails here.")
    assert.equal(label.textContent, "Done · Report ready")
    assert.ok(label.classList.contains("truncate"))
    await frame({ ...root, turn_id: "unrelated", events: [{ kind: "answer", text: "Ignore me" }] })
    assert.equal(label.textContent, "Done · Report ready")
    await complete("code", "```js\nalert(1)\n```")
    assert.equal(label.textContent, "Done")
  })

  await t.test("a socket success before POST completion is acknowledged once and typing interrupts Done", async t => {
    const { host, frame, send, history } = await mount(t, [], { theater: true })
    const post = Promise.withResolvers()
    send.mock.mockImplementationOnce(() => post.promise)
    const text = host.querySelector("textarea")
    await input(text, root.prompt)
    await press(host.querySelector('[aria-label="Send"]'))
    await frame(root)
    assert.equal(phase(host), "launching")
    history.mock.mockImplementation(async () => ({ turns: [root] }))
    await act(async () => post.resolve({ turn: root }))
    assert.equal(phase(host), "completing")
    await input(text, "next")
    assert.equal(phase(host), "typing")
    await frame(root)
    assert.equal(phase(host), "typing")
  })

  await t.test("canceled, failed and waiting roots never congratulate the user", async t => {
    const { host, frame } = await mount(t, [], { theater: true })
    for (const status of ["canceled", "failed", "waiting_for_user"]) {
      await frame({ ...root, turn_id: status, status: "running" })
      assert.equal(phase(host), "launching")
      await frame({ ...root, turn_id: status, status })
      assert.equal(phase(host), status === "waiting_for_user" ? "waiting" : "ready")
    }
    assert.match(host.textContent, /Waiting for you/)
  })

  await t.test("a disconnected local folder takes priority over turn activity", async t => {
    const { host, render, bridge } = await mount(t, [{ ...root, status: "running" }], { theater: true })
    bridge.activeWorkspace = { kind: "local", online: false }
    await render(true)
    assert.equal(phase(host), "offline")
    assert.match(host.textContent, /Local folder disconnected — open it again to continue/)
  })

  await t.test("thread changes and replayed turn IDs cannot trigger Done, and a new turn cuts it short", async t => {
    const { CopilotPill } = await server.ssrLoadModule("/src/components/chat/CopilotPill.tsx")
    const host = find("#root")
    const app = createRoot(host)
    t.after(() => act(async () => app.unmount()))
    const show = (threadId, turn_id, status) => act(async () => app.render(createElement(CopilotPill, {
      threadId, roots: [{ thread_id: threadId, turn_id, status }], resumed: new Set(), draft: { files: [], prompt: "" },
    })))
    await show("a", "one", "running")
    assert.equal(phase(host), "working")
    await show("b", "one", "succeeded")
    assert.equal(phase(host), "ready")
    await show("b", "one", "running")
    await show("b", "one", "succeeded")
    assert.equal(phase(host), "ready")
    await show("b", "two", "pending")
    await show("b", "two", "succeeded")
    assert.equal(phase(host), "completing")
    await show("b", "three", "pending")
    assert.equal(phase(host), "launching")
    await show("b", "unrelated", "succeeded")
    assert.equal(phase(host), "ready")
  })

  await t.test("the Pill and both viewport layers circle, fast replies finish the wave and reduced motion stops everything", async t => {
    const { IridescentViewport } = await server.ssrLoadModule("/src/components/ui/iridescent-viewport.tsx")
    const { IridescentFrame } = await server.ssrLoadModule("/src/components/ui/iridescent-frame.tsx")
    const preference = new window.EventTarget()
    preference.matches = false
    t.mock.method(globalThis, "matchMedia", () => preference)
    const animations = []
    Element.prototype.animate = (frames, timing) => {
      const animation = { frames, timing, effect: { getComputedTiming: () => ({ progress: 0.25 }) }, cancel: t.mock.fn() }
      animations.push(animation)
      return animation
    }
    const app = createRoot(find("#root"))
    t.after(async () => {
      await act(async () => app.unmount())
      delete Element.prototype.animate
    })
    const render = phase => act(async () => app.render(createElement("div", null,
      createElement(IridescentViewport, { phase }), createElement(IridescentFrame, { phase }, "Ready"))))
    await render("ready")
    assert.equal(animations.length, 0)
    const spins = duration => animations.filter(a => a.timing.duration === duration && a.frames[0]?.transform?.startsWith("rotate"))
    await render("typing")
    assert.equal(spins(6000).length, 1)
    await render("composing")
    assert.equal(spins(14000)[0].frames[0].transform, "rotate(90deg)")
    await render("working")
    assert.equal(spins(4200).length, 3)
    for (const spin of spins(4200)) {
      assert.equal(spin.timing.iterations, Infinity)
      assert.equal(spin.timing.easing, "linear")
      const [start, end] = spin.frames.map(frame => parseFloat(frame.transform.slice(7)))
      assert.equal(end - start, 360)
    }
    await render("ready")
    await render("launching")
    assert.equal(spins(1800).length, 3)
    const wave = animations.find(a => a.timing.duration === 580 && a.frames[0].transform === "scale(.15)")
    assert.equal(wave.frames.at(-1).transform, "scale(1.65)")
    assert.deepEqual(wave.frames.map(f => f.opacity), [0, 0.42, 0])
    await render("completing")
    const fade = animations.find(a => a.timing.delay > 0)
    assert.equal(fade.frames.at(-1).opacity, 0)
    assert.equal(wave.cancel.mock.callCount(), 0)
    preference.matches = true
    preference.dispatchEvent(new window.Event("change"))
    assert.ok(animations.every(a => a.cancel.mock.callCount() > 0))
    const count = animations.length
    await render("launching")
    await render("working")
    await render("completing")
    await render("typing")
    await render("composing")
    await render("waiting")
    assert.equal(animations.length, count)
  })

  await t.test("Theater keeps the glow during control without a focus ring and hides it during Snip and disconnect", async t => {
    const { DesktopTheater } = await server.ssrLoadModule("/src/components/sandbox/DesktopTheater.tsx")
    const app = createRoot(find("#root"))
    t.after(() => act(async () => app.unmount()))
    let host, vncHost
    const setHost = node => { vncHost = node }
    const render = (interactive = false, snipping = false, connection = "connected") => act(async () => {
      app.render(createElement(DesktopTheater, {
        stage: { running: true, vnc: { interactive, connection, setHost, getCanvas: () => null } },
        state: "running", snipping, setCopilotHost: node => { host = node },
      }))
    })
    const glow = () => find('[data-slot="iridescent-viewport"]')
    await render()
    assert.equal(glow().getAttribute("aria-hidden"), "true")
    assert.ok(glow().classList.contains("pointer-events-none"))
    assert.equal(glow().children.length, 0)
    const pill = document.createElement("div")
    pill.dataset.phase = "launching"
    await act(async () => { host.append(pill) })
    assert.equal(glow().dataset.phase, "launching")
    assert.ok(glow().classList.contains("z-10"))
    assert.equal(glow().querySelectorAll('[style*="conic-gradient"]').length, 2)
    assert.ok(glow().querySelector('[style*="mask-composite: exclude"]'))
    await act(async () => { pill.dataset.phase = "working" })
    assert.equal(glow().dataset.phase, "working")
    const lighting = glow().firstElementChild
    await render(true)
    assert.equal(glow().dataset.phase, "working")
    assert.equal(glow().firstElementChild, lighting)
    const dialog = find('[role="dialog"]')
    assert.equal(dialog.querySelector('.inset-0[class*="ring-primary"]'), null)
    assert.ok(dialog.classList.contains("focus:outline-none"))
    assert.ok(vncHost.classList.contains("[&_canvas]:outline-none"))
    assert.ok(vncHost.classList.contains("[&_div]:outline-none"))
    await render(false, true)
    assert.equal(glow(), null)
    assert.ok(host.parentElement.hidden)
    await render(false, false, "disconnected")
    assert.equal(glow(), null)
    await render()
    assert.equal(glow().dataset.phase, "working")
    await act(async () => { pill.dataset.phase = "completing" })
    assert.equal(glow().dataset.phase, "completing")
    await act(async () => { pill.remove() })
    assert.equal(glow().children.length, 0)
  })

  await t.test("Ctrl+V, file fallback and snips preserve draft and model across portal mounts, release every thumbnail", async t => {
    const urls = []
    const revoked = []
    t.mock.method(URL, "createObjectURL", () => {
      const url = "blob:local-" + urls.length
      urls.push(url)
      return url
    })
    t.mock.method(URL, "revokeObjectURL", url => revoked.push(url))
    const { render, host, sockets, snip, upload, quota, send, history } = await mount(t)
    const text = byName("Message")
    await input(text, "Look here")
    await press(byName("Model"))
    await press(byName("Original"))
    assert.equal(await paste(text, { items: [{ kind: "string" }], files: [] }), false)
    const picture = file("clip.png")
    const pending = Promise.withResolvers()
    upload.mock.mockImplementationOnce(() => pending.promise)
    assert.equal(await paste(text, { items: [{ kind: "file", getAsFile: () => picture }], files: [picture] }), true)
    assert.equal(upload.mock.callCount(), 1)
    assert.equal(find("form img").src, urls[0])
    assert.ok(byName("Send").disabled)
    await render(true)
    const pill = host.querySelector("textarea")
    assert.equal(pill.value, "Look here")
    assert.ok(host.querySelector("img"))
    assert.equal(sockets.length, 1)
    assert.equal(quota.mock.callCount(), 1)
    await act(async () => pending.resolve({ attachment_id: "clip", name: "clip.png", size_bytes: 4 }))
    await input(pill, "Updated in Theater")
    assert.equal(text.value, "Updated in Theater")
    assert.equal(await paste(pill, { files: [file("note.txt", "text/plain")] }), true)
    await snip(file("snip.png"))
    assert.match(host.textContent, /snip.png/)
    assert.equal(upload.mock.callCount(), 3)
    await press(host.querySelector('[aria-label="Remove clip.png"]'))
    assert.equal(find("form img").alt, "snip.png")
    assert.ok(revoked.includes(urls[0]))
    await render(false)
    assert.equal(host.children.length, 0)
    assert.equal(text.value, "Updated in Theater")
    assert.match(find("#root form").textContent, /note.txt/)
    await render(true)
    const post = Promise.withResolvers()
    send.mock.mockImplementationOnce(() => post.promise)
    await press(host.querySelector('[aria-label="Send"]'))
    assert.deepEqual(send.mock.calls[0].arguments, ["chat", {
      prompt: "Updated in Theater", model: "codex:base", attachment_ids: ["id-note.txt", "id-snip.png"],
    }])
    assert.equal(text.value, "")
    assert.deepEqual(revoked.sort(), urls.sort())
    assert.equal(find("article img").getAttribute("src"), "/api/threads/chat/attachments/id-snip.png/preview")
    assert.equal(byName("Download note.txt").getAttribute("href"), "/api/threads/chat/attachments/id-note.txt/download")
    const turn = { ...root, attachments: [{ name: "snip.png", attachment_id: "id-snip.png", size_bytes: 4 }] }
    history.mock.mockImplementation(async () => ({ turns: [turn] }))
    await act(async () => post.resolve({ turn }))
    await render(false)
    await press(byName("Expand snip.png"))
    assert.equal(find('[role="dialog"] img').getAttribute("src"), "/api/threads/chat/attachments/id-snip.png/preview")
    assert.equal(find('[role="dialog"] a').getAttribute("href"), "/api/threads/chat/attachments/id-snip.png/download")
  })

  await t.test("a removed upload stays removed, and a rejected send restores attachments and prompt", async t => {
    const { upload, send, snip } = await mount(t)
    const pending = Promise.withResolvers()
    upload.mock.mockImplementationOnce(() => pending.promise)
    await snip(file("first.txt", "text/plain"))
    await press(byName("Remove first.txt"))
    await act(async () => pending.resolve({ attachment_id: "first", name: "first.txt" }))
    assert.equal(byName("Remove first.txt"), null)
    await snip(file("keep.txt", "text/plain"))
    await input(byName("Message"), "Keep me")
    send.mock.mockImplementationOnce(async () => { throw new Error("offline") })
    await press(byName("Send"))
    assert.equal(byName("Message").value, "Keep me")
    assert.ok(byName("Remove keep.txt"))
    assert.equal(find("article"), null)
  })

  await t.test("handoff takes control, releases before resume and cannot submit twice across both surfaces", async t => {
    const { bridge, send, history, host } = await mount(t, [waiting], { theater: true })
    assert.match(find("article").textContent, /Sign in.*Complete login/)
    await press(action("Take over desktop"))
    assert.deepEqual(bridge.takeOver.mock.calls[0].arguments, ["root"])
    await press(host.querySelector("[aria-expanded]"))
    assert.match(host.textContent, /Waiting for you/)
    const post = Promise.withResolvers()
    send.mock.mockImplementationOnce(() => {
      assert.equal(bridge.releaseControl.mock.callCount(), 1)
      return post.promise
    })
    const resume = "I'm done, continue"
    await press([...host.querySelectorAll("button")].find(b => b.textContent === resume))
    assert.equal(action(resume).disabled, true)
    await press(action(resume))
    assert.equal(send.mock.callCount(), 1)
    assert.deepEqual(send.mock.calls[0].arguments, ["chat", { prompt: "", resume_of_turn_id: "root" }])
    const turn = { turn_id: "resumed", resume_of_turn_id: "root", status: "running" }
    history.mock.mockImplementation(async () => ({ turns: [waiting, turn] }))
    await act(async () => post.resolve({ turn }))
    assert.match(find("article").textContent, /Continued/)
    assert.ok(!action(resume))
    assert.ok(!action("Take over desktop"))
    assert.equal(bridge.releaseControl.mock.callCount(), 1)
  })

  await t.test("a stale post-send snapshot cannot reopen an accepted handoff, and Stop cancels the resumed root", async t => {
    const { send, host, history } = await mount(t, [waiting], { theater: true })
    const frame = () => host.querySelector('[data-slot="iridescent-frame"]')
    assert.equal(frame().dataset.tone, "waiting")
    const resumed = { turn_id: "resumed", status: "running", resume_of_turn_id: "root" }
    send.mock.mockImplementationOnce(async () => ({ turn: resumed }))
    await press(action("I'm done, continue"))
    assert.equal(history.mock.callCount(), 2)
    assert.ok(!action("I'm done, continue"))
    assert.match(find("article").textContent, /Continued/)
    assert.equal(frame().dataset.tone, "working")
    const cancel = t.mock.method(api, "cancel", async () => {})
    history.mock.mockImplementationOnce(async () => ({ turns: [waiting, { ...resumed, status: "canceled" }] }))
    await press(host.querySelector('[aria-label="Stop"]'))
    assert.deepEqual(cancel.mock.calls[0].arguments, ["resumed"])
    assert.match(host.textContent, /Ready/)
    assert.equal(frame().dataset.tone, "ready")
  })

  await t.test("desktop opt-out and failed resume leave the handoff retryable", async t => {
    const { send } = await mount(t, [{ ...waiting, events: [
      status({ status: "waiting_for_user", handoff: { ...handoff, open_desktop: false } }),
    ] }])
    assert.ok(!action("Take over desktop"))
    send.mock.mockImplementationOnce(async () => { throw new Error("retry") })
    await press(action("I'm done, continue"))
    assert.equal(action("I'm done, continue").disabled, false)
    await press(action("I'm done, continue"))
    assert.match(find("article").textContent, /Continued/)
  })

  await t.test("terminal deliverables use the workspace image, media and source viewers with direct downloads", async t => {
    const deliverables = ["a.png", "b.mp4", "c.txt"].map((name, index) => ({
      path: "docs/" + name, name, kind: ["image", "video", "code"][index], size_bytes: 2048,
    }))
    await mount(t, [{ ...root, events: [
      status({ sequence: 1, status: "running", deliverables: [{ name: "stale" }] }), status({ deliverables }),
    ] }])
    assert.doesNotMatch(find("article").textContent, /stale/)
    assert.match(byName("Deliverables").textContent, /2 KB/)
    for (const [name, tag, route] of [["a.png", "img", "preview"], ["b.mp4", "video", "media"]]) {
      assert.equal(byName("Download " + name).getAttribute("href"), "/api/sandbox/download?path=docs%2F" + name)
      await press(byName("Preview " + name))
      assert.equal(find('[role="dialog"] ' + tag).getAttribute("src"), "/api/sandbox/" + route + "?path=docs%2F" + name)
      await key(document, "Escape")
    }
    const source = t.mock.method(globalThis, "fetch", async () => new Response("plain source"))
    await press(byName("Preview c.txt"))
    assert.equal(source.mock.calls[0].arguments[0], "/api/sandbox/source?path=docs%2Fc.txt")
    assert.equal(find('[role="dialog"] pre').textContent, "plain source")
  })

  await t.test("Cross-check offers selectable alternate engines only, sends the chosen key and preserves unsent text", async t => {
    const { render, send } = await mount(t, [root])
    await render(false, { ...config, policy: { ...config.policy, allow_model_selection: false } })
    assert.ok(!action("Cross-check"))
    await render(false, { ...config, model_catalog: config.model_catalog.filter(p => p.engine !== "claude") })
    assert.ok(!action("Cross-check"))
    await render(false)
    await input(byName("Message"), "My next question")
    await key(action("Cross-check"), "Enter")
    const menu = find('[role="menu"]')
    assert.match(menu.textContent, /Claude/)
    assert.doesNotMatch(menu.textContent, /Codex|Original|Hidden|Offline|Unavailable|Empty/)
    const choices = [...menu.querySelectorAll('[role="menuitem"]')]
    assert.deepEqual(choices.map(item => item.textContent), ["First", "Second"])
    await press(choices[1])
    assert.deepEqual(send.mock.calls[0].arguments, ["chat", {
      prompt: "Cross-check the previous response and verify workspace outputs.", model: "claude:two", review_of_turn_id: "root",
    }])
    assert.equal(find('article [data-slot="badge"]').textContent, "Cross-check")
    assert.equal(byName("Message").value, "My next question")
  })

  await t.test("cross-tab frames survive a history race, update activity, and hide details on policy change", async t => {
    const pending = Promise.withResolvers()
    const { render, host, frame, bridge, sockets } = await mount(t, [], { pending, theater: true })
    const update = { ...root, status: "running", events: [
      { kind: "detail", sequence: 1, turn_id: "root", work: { kind: "command", phase: "running", target: "lint" } },
    ] }
    await frame(update)
    await frame({ ...root, thread_id: "other", turn_id: "other", prompt: "Not ours" })
    await act(async () => pending.resolve({ turns: [] }))
    assert.equal(document.querySelectorAll("article").length, 1)
    assert.equal(bridge.reportActivity.mock.callCount(), 2)
    assert.match(host.textContent, /Running lint/)
    assert.ok(host.querySelector('[aria-label="Stop"]'))
    assert.ok(!action("Cross-check"))
    await frame({ ...root, events: [{ kind: "answer", sequence: 2, turn_id: "root", text: "Finished" }] })
    assert.equal(phase(host), "completing")
    assert.match(host.textContent, /Done/)
    await press(host.querySelector("[aria-expanded]"))
    assert.equal(phase(host), "ready")
    assert.match(host.textContent, /Do it.*Finished/)
    await render(true, { ...config, policy: { ...config.policy, show_execution_details: false } })
    assert.equal(sockets[0].onmessage, null)
    await frame(update)
    assert.match(host.textContent, /Working…/)
    assert.doesNotMatch(host.textContent, /lint/)
    assert.doesNotMatch(JSON.stringify(bridge.reportActivity.mock.calls.at(-1).arguments), /lint|engine/)
  })
})
