import assert from "node:assert/strict"
import test from "node:test"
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
const device = { id: "mac", name: "This browser", platform: "browser", online: true, roots: [
  { id: "src", name: "app", access_mode: "read_write" },
  { id: "ref", name: "notes", access_mode: "read_only" },
] }
const local = { kind: "local", device_id: "mac", device_name: "This browser", root_id: "src",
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
  function assertSelected(name) {
    const menu = byName("Choose workspace")
    assert.equal(menu.querySelectorAll(".lucide-check").length, 1)
    assert.equal(menu.querySelector('[aria-pressed="true"] .lucide-check').closest("button").textContent, name)
  }

  function mount(t, component = AppShell) {
    const app = createRoot(find("#root"))
    t.after(async () => { await act(async () => app.unmount()) })
    return props => act(async () => app.render(createElement(component, { config, ...props })))
  }

  async function chat(t, threads = []) {
    window.showDirectoryPicker = async () => { throw new Error("Expected a mounted folder") }
    t.after(() => { delete window.showDirectoryPicker })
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
    assert.equal(byName("Choose workspace").textContent, "No workspaceCloudNew folderReportLocalOpen folder…appnotes")
    assertSelected("No workspace")
    assert.ok(action("Report").querySelector(".lucide-folder"))
    assert.ok(action("notes").querySelector(".lucide-laptop"))
    await press(action("New folder"))
    await input(byName("Cloud folder name"), "  Draft  ")
    await press(action("Create"))
    assert.deepEqual(create.mock.calls[0].arguments, ["Draft"])
    assert.equal(picker().textContent, "Draft")
    assert.ok(picker().querySelector(".lucide-cloud"))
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
    await press(action("app"))
    assert.equal(picker().textContent, "app")
    assert.ok(picker().querySelector(".lucide-laptop"))
    await checkCompatibility()
    await press(picker())
    assertSelected("app")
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
    await press(action("app"))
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
    assert.equal(find('form [title="app"]').textContent, "app")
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
    assert.equal(picker().textContent, "Report")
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

  await t.test("a legacy chat keeps its default workspace distinct from an explicit No workspace", async t => {
    await chat(t, [{ id: "legacy", title: "Legacy" }])
    assert.equal(picker(), null)
    assert.match(find("form").textContent, /Default workspace/)
  })

  await t.test("offline local chat blocks keyboard and button sends and recovers after refresh", async t => {
    const thread = { id: "old", title: "Project", workspace: { ...local, online: false } }
    const { list, post } = await chat(t, [thread])
    assert.equal(picker(), null)
    assert.ok(action("Project").querySelector('[title="This browser · app (Offline)"]'))
    await input(byName("Message"), "Check")
    assert.match(content(), /Local folder disconnected — open it again to continue/)
    assert.ok(byName("Send").disabled)
    await key(byName("Message"), "Enter")
    assert.equal(post.mock.callCount(), 0)
    await press(byName("Files"))
    assert.match(content(), /Local folder is disconnected/)
    await escape()
    list.mock.mockImplementation(async () => ({ threads: [{ ...thread, workspace: local }] }))
    await press(action("Refresh"))
    assert.equal(byName("Send").disabled, false)
    assert.doesNotMatch(content(), /Local folder disconnected/)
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
    assert.match(content(), /Local folder is disconnected\. Open it again to browse files\./)
    assert.equal(calls.length, 0)
    for (const [workspace, query] of [[cloud, "workspace_kind=cloud&workspace_id=c"],
      [local, "workspace_kind=local&device_id=mac&root_id=src"]]) {
      await show(workspace)
      assert.equal(calls.at(-1), "/api/sandbox/files?path=.&" + query)
      if (workspace === local) assert.match(content(), /This browser · appRW/)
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
    assert.match(content(), /This browser · notesRO/)
    await show(undefined)
    assert.equal(calls.at(-1), "/api/sandbox/files?path=.")
  })

  await t.test("unsupported browsers still create and reselect cloud folders without showing device actions", async t => {
    const projects = []
    const calls = []
    t.mock.method(globalThis, "fetch", async (url, { method, body }) => {
      if (url === "/api/threads") return Response.json({ threads: [] })
      if (url === "/api/workspaces") return Response.json({ devices: [device], cloud: projects })
      if (url === "/api/workspaces/cloud") {
        calls.push([method, JSON.parse(body)])
        projects.push({ id: "new", name: "Project" })
        return Response.json({ workspace: projects[0] })
      }
      return Response.json({})
    })
    await mount(t)()
    await press(picker())
    assert.equal(byName("Choose workspace").textContent,
      "No workspaceCloudNew folderLocalLocal folders require Chrome or Edge")
    await press(action("New folder"))
    const field = byName("Cloud folder name")
    await input(field, "  ")
    assert.ok(action("Create").disabled)
    await key(field, "Enter")
    assert.deepEqual(calls, [])
    await input(field, "  Project  ")
    await key(field, "Enter")
    assert.deepEqual(calls, [["POST", { name: "Project" }]])
    assert.equal(picker().textContent, "Project")
    await press(picker())
    assertSelected("Project")
    await press(action("No workspace"))
    assert.equal(picker().textContent, "No workspace")
    await press(picker())
    assertSelected("No workspace")
    await press(action("Project"))
    assert.equal(picker().textContent, "Project")
    assert.equal(calls.length, 1)
  })
})
