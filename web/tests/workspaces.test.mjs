import assert from "node:assert/strict"
import test from "node:test"
import { setTimeout as delay } from "node:timers/promises"
import { act, createElement } from "react"
import { mounted } from "./mounted.mjs"

const config = {
  user: { id: "ann", username: "Ann", role: "user" }, sandbox: { state: "paused" },
  policy: { allow_model_selection: true },
  model_catalog: [
    { engine: "antigravity", name: "Antigravity", supports_cloud_files: false, supports_local_mcp: false,
      models: [{ id: "text", name: "Gemini" }] },
    { engine: "codex", name: "Codex", models: [{ id: "code", name: "Code" }] },
  ],
}
const cloud = { kind: "cloud", id: "c", name: "Report" }
const device = { id: "mac", name: "MacBook", platform: "macOS", online: true, roots: [
  { id: "src", name: "app", access_mode: "read_write" },
  { id: "ref", name: "notes", access_mode: "read_only" },
] }
const local = { kind: "local", device_id: "mac", device_name: "MacBook", root_id: "src",
  name: "app", access_mode: "read_write", online: true }

test("unified workspaces", async t => {
  const { createRoot, server, window, press, byName, action, input, key, find } = await mounted(t)
  globalThis.matchMedia = query => ({ matches: query.includes("1024px"), addEventListener() {}, removeEventListener() {} })
  const { AppShell } = await server.ssrLoadModule("/src/components/layout/AppShell.tsx")
  const { FilesDrawer } = await server.ssrLoadModule("/src/components/sandbox/FilesDrawer.tsx")
  const { api } = await server.ssrLoadModule("/src/api/client.ts")
  const escape = () => key(document.activeElement, "Escape")
  const picker = () => byName("Workspace")
  const model = () => byName("Model")
  const content = () => document.body.textContent
  function mount(t, component = AppShell) {
    const app = createRoot(find("#root"))
    t.after(async () => { await act(async () => app.unmount()) })
    return props => act(async () => app.render(createElement(component, { config, ...props })))
  }

  async function chat(t, threads = []) {
    const list = t.mock.method(api, "threads", async () => ({ threads }))
    t.mock.method(api, "history", async () => ({ turns: [] }))
    t.mock.method(api, "myUsage", async () => ({}))
    t.mock.method(api, "workspaces", async () => ({
      cloud: [cloud], devices: [device, { ...device, id: "offline", name: "PC", online: false }],
    }))
    const post = t.mock.method(api, "send", async () => ({ turn: { turn_id: "t", status: "succeeded" } }))
    await mount(t)()
    return { list, post }
  }

  await t.test("None, create cloud, choose local and return to None apply capabilities to clicks and shortcuts", async t => {
    await chat(t)
    const create = t.mock.method(api, "createCloudWorkspace", async name => ({ workspace: { name, id: "new" } }))
    assert.equal(picker().textContent, "No workspace")
    await press(model())
    await press(byName("Gemini"))
    assert.equal(model().textContent, "Gemini")
    await press(picker())
    assert.ok(byName("PC · app").disabled)
    assert.match(byName("MacBook · notes").textContent, /RO/)
    await press(action("New cloud workspace"))
    await input(byName("Cloud workspace name"), "  Draft  ")
    await press(action("Create"))
    assert.deepEqual(create.mock.calls[0].arguments, ["Draft"])
    assert.equal(picker().textContent, "Cloud · Draft")
    async function checkCompatibility() {
      assert.equal(model().textContent, "Auto")
      await press(model())
      assert.equal(byName("Codex").getAttribute("aria-pressed"), "true")
      await press(byName("Antigravity"))
      assert.ok(byName("Gemini").disabled)
      assert.match(byName("Gemini").textContent, /Text only/)
      await key(byName("Search models"), "1", { ctrlKey: true })
      await key(byName("Search models"), "Enter")
      assert.equal(model().textContent, "Auto")
      await escape()
    }
    await checkCompatibility()
    await press(picker())
    await press(byName("MacBook · app"))
    assert.equal(picker().textContent, "MacBook · app")
    await checkCompatibility()
    await press(picker())
    await press(action("No workspace"))
    await press(model())
    assert.equal(byName("Gemini").disabled, false)
    await press(byName("Gemini"))
    assert.equal(model().textContent, "Gemini")
  })

  await t.test("two uploads lock one local selection before creation resolves and send reuses the thread", async t => {
    const { post } = await chat(t)
    const pending = Promise.withResolvers()
    const create = t.mock.method(api, "create", () => pending.promise)
    const upload = t.mock.method(api, "upload", async (_, file) => ({ name: file.name, attachment_id: file.name }))
    await press(picker())
    await press(byName("MacBook · app"))
    await input(byName("Message"), "Review")
    const files = ["a.txt", "b.txt"].map(name => new window.File(["test"], name))
    const drop = new window.Event("drop", { bubbles: true, cancelable: true })
    Object.defineProperty(drop, "dataTransfer", { value: { files } })
    await act(async () => { find("form").dispatchEvent(drop) })
    assert.equal(picker(), null)
    assert.ok(byName("Send").disabled)
    assert.deepEqual(create.mock.calls.map(c => c.arguments), [[undefined, { kind: "local", device_id: "mac", root_id: "src" }]])
    await act(async () => pending.resolve({ thread: { id: "chat", workspace: local } }))
    assert.deepEqual(upload.mock.calls.map(c => c.arguments[0]), ["chat", "chat"])
    assert.equal(picker(), null)
    assert.match(find("form").textContent, /MacBook · app/)
    await press(byName("Send"))
    assert.deepEqual(post.mock.calls[0].arguments, ["chat", { prompt: "Review", attachment_ids: ["a.txt", "b.txt"] }])
    assert.equal(create.mock.callCount(), 1)
  })

  await t.test("a same-tick selection, send, late picker callback and upload share one immutable binding", async t => {
    const { useConversation } = await server.ssrLoadModule("/src/components/chat/useConversation.ts")
    const pending = Promise.withResolvers()
    const create = t.mock.method(api, "create", () => pending.promise)
    const post = t.mock.method(api, "send", async () => ({ turn: { turn_id: "turn", status: "succeeded" } }))
    const upload = t.mock.method(api, "upload", async () => ({}))
    t.mock.method(api, "history", async () => ({ turns: [] }))
    let chat
    function Harness() {
      chat = useConversation(undefined, () => {}, false)
      return null
    }
    await mount(t, Harness)()
    const choose = chat.chooseWorkspace
    await act(async () => {
      choose(cloud)
      const sending = chat.send({ prompt: "Test" })
      choose(local)
      const uploading = chat.upload(new window.File(["test"], "test.txt"))
      assert.deepEqual(create.mock.calls.map(c => c.arguments), [["Test", { kind: "cloud", id: "c" }]])
      pending.resolve({ thread: { id: "bound", workspace: cloud } })
      await Promise.all([sending, uploading])
    })
    assert.equal(upload.mock.calls[0].arguments[0], "bound")
    assert.equal(post.mock.calls[0].arguments[0], "bound")
    assert.deepEqual(chat.workspace, cloud)
    assert.equal(chat.chooseWorkspace, undefined)
  })

  await t.test("first send pins cloud IDs, creation failure unlocks and retry binds explicit None", async t => {
    const { post } = await chat(t)
    const pending = Promise.withResolvers()
    const create = t.mock.method(api, "create", () => pending.promise)
    await press(picker())
    await press(action("Report"))
    await input(byName("Message"), "Hello")
    await press(byName("Send"))
    assert.equal(picker(), null)
    assert.deepEqual(create.mock.calls[0].arguments, ["Hello", { kind: "cloud", id: "c" }])
    await act(async () => { pending.reject(new Error("Try again")) })
    assert.equal(picker().textContent, "Cloud · Report")
    assert.equal(byName("Message").value, "Hello")
    await press(picker())
    await press(action("No workspace"))
    create.mock.mockImplementationOnce(async () => ({ thread: { id: "new", workspace: { kind: "none" } } }))
    await press(byName("Send"))
    assert.deepEqual(create.mock.calls[1].arguments, ["Hello", { kind: "none" }])
    assert.equal(post.mock.callCount(), 1)
    assert.equal(picker(), null)
    assert.match(find("form").textContent, /No workspace/)
  })

  await t.test("offline local chat blocks keyboard and button sends and recovers after refresh", async t => {
    const thread = { id: "old", title: "Project", workspace: { ...local, online: false } }
    const { list, post } = await chat(t, [thread])
    assert.equal(picker(), null)
    assert.ok(action("Project").querySelector('[title="MacBook · app (Offline)"]'))
    await input(byName("Message"), "Check")
    assert.match(content(), /Device offline — reconnect yumibot-local to continue/)
    assert.ok(byName("Send").disabled)
    await key(byName("Message"), "Enter")
    assert.equal(post.mock.callCount(), 0)
    await press(byName("Files"))
    assert.match(content(), /Local device is offline/)
    await escape()
    list.mock.mockImplementation(async () => ({ threads: [{ ...thread, workspace: local }] }))
    await press(action("Refresh"))
    assert.equal(byName("Send").disabled, false)
    assert.doesNotMatch(content(), /Device offline/)
  })

  await t.test("file requests and nested previews retain scope, reset to root and skip unavailable workspaces", async t => {
    const render = mount(t, FilesDrawer)
    const show = workspace => render({ open: true, onOpenChange() {}, workspace })
    const names = ["docs", "movie.mp4", "read.txt", "pic.png"]
    const calls = []
    t.mock.method(globalThis, "fetch", async url => {
      calls.push(url)
      return url.includes("/source?") ? new Response("Content") :
        Response.json({ entries: names.map(name => ({ name, is_dir: name === "docs", size_bytes: 1 })) })
    })
    await show({ kind: "none" })
    assert.match(content(), /This chat has no workspace\. Start a chat with a Cloud or Local workspace to browse files\./)
    await show({ ...local, online: undefined })
    assert.match(content(), /Local device is offline\. Reconnect yumibot-local to browse files\./)
    assert.equal(calls.length, 0)
    for (const [workspace, query] of [[cloud, "workspace_kind=cloud&workspace_id=c"],
      [local, "workspace_kind=local&device_id=mac&root_id=src"]]) {
      await show(workspace)
      assert.equal(calls.at(-1), "/api/sandbox/files?path=.&" + query)
      if (workspace === local) assert.match(content(), /MacBook · appRW/)
      await press(action("docs"))
      assert.equal(calls.at(-1), "/api/sandbox/files?path=docs&" + query)
      for (const [name, tag, endpoint] of [["pic.png", "img", "preview"], ["movie.mp4", "video", "media"], ["read.txt", null, "source"]]) {
        const suffix = "?path=docs%2F" + name + "&" + query
        const download = "/api/sandbox/download" + suffix
        assert.equal(byName("Download " + name).getAttribute("href"), download)
        await press(action(name))
        assert.equal(byName("Download original").getAttribute("href"), download)
        assert.equal(tag ? find(tag).getAttribute("src") : calls.at(-1), "/api/sandbox/" + endpoint + suffix)
        await escape()
      }
    }
    await show({ ...local, root_id: "ref", name: "notes", access_mode: "read_only" })
    assert.equal(calls.at(-1), "/api/sandbox/files?path=.&workspace_kind=local&device_id=mac&root_id=ref")
    assert.match(content(), /MacBook · notesRO/)
    await show(undefined)
    assert.equal(calls.at(-1), "/api/sandbox/files?path=.")
  })

  await t.test("member opens Local devices directly, pairs, refreshes, revokes and manages cloud projects", async t => {
    const calls = []
    let devices = [device]
    let projects = []
    const command = "yumibot-local pair one-time"
    let expires = Date.now() + 60_000
    t.mock.method(globalThis, "fetch", async (url, { method, body }) => {
      const data = body && JSON.parse(body)
      calls.push([method, url, data])
      if (url === "/api/threads") return Response.json({ threads: [] })
      if (url === "/api/workspaces") return Response.json({ devices, cloud: projects })
      if (url === "/api/local/pair") return Response.json({ command, token: "omit", expires_at: new Date(expires).toISOString() })
      if (url === "/api/local/devices/mac" && method === "DELETE") devices = []
      if (url.startsWith("/api/workspaces/cloud")) projects = method === "DELETE" ? [] : [{ id: "c", name: data.name }]
      return Response.json({})
    })
    const copy = t.mock.fn(async () => {})
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText: copy } })
    t.after(() => { delete navigator.clipboard })
    await server.ssrLoadModule("/src/components/admin/AdminSettings.tsx")
    await mount(t)()
    await press(picker())
    assert.equal(byName("Open local folder…"), null)
    await press(action("Background CLI devices…"))
    for (let i = 0; !byName("Local devices") && i < 50; i++) await act(async () => { await delay(20) })
    assert.equal(byName("Local devices").getAttribute("aria-current"), "page")
    assert.equal(byName("Providers"), null)
    assert.match(content(), /MacBookOnline.*macOS.*app · Read\/Write.*notes · Read-only/)
    const advanced = find("details")
    assert.equal(advanced.open, false)
    assert.equal(advanced.querySelector("summary").textContent, "Advanced: background CLI connection")
    await press(advanced.querySelector("summary"))
    assert.equal(advanced.open, true)
    await input(byName("Device name"), "Work")
    await press(action("Generate pairing command"))
    assert.deepEqual(calls.at(-1), ["POST", "/api/local/pair", { name: "Work" }])
    assert.equal(find("code").textContent, command)
    assert.match(content(), /Expires/)
    await press(action("Copy"))
    assert.deepEqual(copy.mock.calls[0].arguments, [command])
    await press(action("Refresh"))
    await press(action("Revoke"))
    assert.equal(calls.some(c => c[0] === "DELETE"), false)
    const confirm = () => find('[data-variant="destructive"]')
    await press(confirm())
    assert.ok(calls.some(([method, url]) => method === "DELETE" && url === "/api/local/devices/mac"))
    assert.doesNotMatch(content(), /MacBook|yumibot-local pair/)
    assert.equal(find("code"), null)
    expires = Date.now() - 1000
    await press(action("Generate pairing command"))
    assert.equal(find("code"), null)
    await input(byName("Cloud workspace name"), "Project")
    await press(action("Create"))
    assert.match(content(), /Project/)
    await press(action("Rename"))
    await input(byName("Rename workspace"), "Renamed")
    await press(action("Save"))
    assert.match(content(), /Renamed/)
    await press(action("Delete"))
    await press(confirm())
    assert.doesNotMatch(content(), /Renamed/)
    assert.deepEqual(calls.filter(c => c[1].includes("/cloud")).map(c => c.slice(0, 2)), [
      ["POST", "/api/workspaces/cloud"], ["PUT", "/api/workspaces/cloud/c"], ["DELETE", "/api/workspaces/cloud/c"],
    ])
    assert.equal(calls.some(c => c[1].startsWith("/api/admin/")), false)
  })
})
