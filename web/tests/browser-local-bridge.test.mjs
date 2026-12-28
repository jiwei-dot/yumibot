import assert from "node:assert/strict"
import { createHash } from "node:crypto"
import test from "node:test"
import { act, createElement } from "react"
import { mounted } from "./mounted.mjs"

const sha = input => createHash("sha256").update(input).digest("hex")
const base64 = input => Buffer.from(input).toString("base64")

class MemoryFile {
  kind = "file"
  constructor(name, data) {
    this.name = name
    this.data = Buffer.from(data)
  }
  async getFile() { return new File([this.data], this.name) }
  async createWritable() {
    let staged
    return {
      write: async bytes => { staged = Buffer.from(bytes) },
      close: async () => { this.data = staged },
    }
  }
}

class Folder {
  kind = "directory"
  children = new Map()
  constructor(name, files = {}) {
    this.name = name
    for (const [key, data] of Object.entries(files)) {
      this.children.set(key, data instanceof Folder ? data : new MemoryFile(key, data))
    }
  }
  async *values() { yield* this.children.values() }
  async getDirectoryHandle(name, options) { return this.lookup(name, options, "directory") }
  async getFileHandle(name, options) { return this.lookup(name, options, "file") }
  lookup(name, options, kind) {
    if (!this.children.has(name) && options?.create) {
      this.children.set(name, kind === "directory" ? new Folder(name) : new MemoryFile(name, ""))
    }
    const item = this.children.get(name)
    if (!item) throw new DOMException("private path", "NotFoundError")
    if (item.kind !== kind) throw new DOMException("private path", "TypeMismatchError")
    return item
  }
}

async function setup(t, autoOpen = true) {
  let bridge
  t.after(() => bridge?.disconnect())
  const ui = await mounted(t)
  bridge = (await ui.server.ssrLoadModule("/src/lib/browserLocalBridge.ts")).browserLocalBridge
  const sockets = []
  const folders = []
  assert.equal(bridge.isSupported(), false)
  ui.window.showDirectoryPicker = async options => {
    assert.deepEqual(options, { mode: "readwrite" })
    if (!folders.length) throw new DOMException("Canceled", "AbortError")
    return folders.shift()
  }
  globalThis.WebSocket = class {
    frames = []
    pending = new Map()
    next = 0
    constructor(url) {
      this.url = url
      if (url.includes("/browser-connect?")) sockets.push(this)
      if (autoOpen) queueMicrotask(() => this.onopen?.())
    }
    close() {
      this.closed = true
      this.onclose?.()
    }
    send(data) {
      assert.ok(!this.closed)
      const frame = JSON.parse(data)
      this.frames.push(frame)
      if (frame.type === "result") {
        this.pending.get(frame.id)(frame)
        this.pending.delete(frame.id)
      }
    }
    request(op, path, args = {}) {
      const id = ++this.next
      const root_id = this.frames[0].roots[0].id
      return new Promise(resolve => {
        this.pending.set(id, resolve)
        this.onmessage({ data: JSON.stringify({ type: "request", id, op, root_id, path, ...args }) })
      })
    }
  }
  return { ...ui, sockets, folders, bridge }
}

test("browser bridge publishes only chosen roots, reconnects, and clears tab access", async t => {
  const { bridge, sockets, folders, window } = await setup(t)
  assert.equal(bridge.isSupported(), true)
  assert.equal(await bridge.pickFolder(), null)
  assert.equal(sockets.length, 0)
  const changes = []
  const unsubscribe = bridge.subscribe(() => changes.push(bridge.getDevice()?.online))
  const readOnly = new Folder("project", { notes: "ok" })
  readOnly.queryPermission = async options => {
    assert.deepEqual(options, { mode: "readwrite" })
    return "denied"
  }
  folders.push(new Folder("project"), readOnly)
  const first = await bridge.pickFolder()
  const [socket] = sockets
  assert.equal(socket.url, `wss://example.org/api/local/browser-connect?device_id=${first.device_id}&name=This%20browser`)
  assert.equal(first.device_name, "This browser")
  assert.equal(first.access_mode, "read_write")
  const hello = { type: "hello", version: 1, platform: "browser", roots: [
    { id: first.root_id, name: "project", access_mode: "read_write" },
  ] }
  assert.deepEqual(socket.frames, [hello])
  const second = await bridge.pickFolder()
  assert.equal(second.device_id, first.device_id)
  assert.notEqual(second.root_id, first.root_id)
  assert.equal(second.access_mode, "read_only")
  const roots = [...hello.roots, { id: second.root_id, name: "project", access_mode: "read_only" }]
  assert.deepEqual(socket.frames[1], { type: "roots", roots })
  assert.deepEqual(bridge.mountedRoots(), roots)
  assert.equal(sockets.length, 1)
  for (const op of ["write", "patch", "mkdir"]) {
    assert.equal((await socket.request(op, "notes", { root_id: second.root_id })).error, "read_only")
  }
  assert.equal((await socket.request("text", "notes", { root_id: second.root_id })).read.content, "ok")

  const timers = []
  t.mock.method(window, "setTimeout", (callback, delay) => { timers.push({ callback, delay }) })
  socket.close()
  assert.equal(bridge.getDevice().online, false)
  assert.equal(timers[0].delay, 1000)
  timers[0].callback()
  await Promise.resolve()
  assert.deepEqual(sockets[1].frames, [{ ...hello, roots }])
  assert.equal(sockets[1].url, socket.url)
  window.dispatchEvent(new Event("session-expired"))
  assert.ok(sockets[1].closed)
  assert.deepEqual(bridge.mountedRoots(), [])
  unsubscribe()
  bridge.disconnect()
  assert.deepEqual(changes, [true, true, false, true, undefined])
})

test("picking waits for an open socket and a drained announcement, and rolls back failed mounts", async t => {
  const { bridge, sockets, folders, window } = await setup(t, false)
  folders.push(new Folder("failed"), new Folder("project"), new Folder("extra"))
  const failed = bridge.pickFolder()
  await Promise.resolve()
  await Promise.resolve()
  sockets[0].onerror()
  await assert.rejects(failed, /connect/)
  assert.deepEqual(bridge.mountedRoots(), [])
  const timers = []
  t.mock.method(window, "setTimeout", (callback, ms) => { if (ms === 10) timers.push(callback) })
  let picked
  const pick = bridge.pickFolder().then(root => { picked = root })
  await Promise.resolve()
  await Promise.resolve()
  const ws = sockets[1]
  assert.deepEqual(ws.frames, [])
  ws.bufferedAmount = 32
  ws.onopen()
  await Promise.resolve()
  assert.equal(ws.frames[0].type, "hello")
  assert.equal(picked, undefined)
  ws.bufferedAmount = 0
  timers.shift()()
  await pick
  assert.equal(picked.name, "project")
  ws.bufferedAmount = 32
  const extra = bridge.pickFolder()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(ws.frames[1].type, "roots")
  ws.bufferedAmount = 0
  timers.shift()()
  assert.equal((await extra).name, "extra")
  ws.close()
  bridge.disconnect()
  assert.equal(bridge.getDevice(), undefined)
})

test("browser file RPCs", async t => {
  const { folders, sockets, bridge } = await setup(t)
  const binary = Buffer.from(Array.from({ length: 131079 }, (_, i) => i % 256))
  const source = "hello 世界\nsecond line\nhello again"
  const project = new Folder("project", {
    "src": new Folder("src", { "main.txt": source, "raw": binary }),
    "a": "hello", "z": "end",
  })
  folders.push(project)
  await bridge.pickFolder()
  const [socket] = sockets
  const request = socket.request.bind(socket)

  await t.test("listing, binary detection, whole-file hash and UTF-8 preview boundary", async () => {
    assert.deepEqual(await request("list", "."), { type: "result", id: 1, entries: [
      { name: "a", is_dir: false, size_bytes: 5 },
      { name: "src", is_dir: true, size_bytes: 0 },
      { name: "z", is_dir: false, size_bytes: 3 },
    ] })
    assert.deepEqual((await request("text", "src/main.txt", { max_bytes: 7 })).read, {
      path: "src/main.txt", content: "hello ", sha256: sha(source), size_bytes: Buffer.byteLength(source), truncated: true,
    })
    assert.deepEqual(await request("text", "src/raw"), { type: "result", id: 3, error: "binary" })
    const many = new Folder("many")
    for (let i = 0; i < 505; i++) many.children.set(String(i), new Folder(String(i)))
    project.children.set("many", many)
    assert.equal((await request("list", "many")).entries.length, 500)
  })

  await t.test("fallback hashes empty files, padding boundaries and multiple blocks", async t => {
    const crypto = Object.getOwnPropertyDescriptor(globalThis, "crypto")
    Object.defineProperty(globalThis, "crypto", { configurable: true, value: {} })
    t.after(() => Object.defineProperty(globalThis, "crypto", crypto))
    for (const n of [0, 55, 56, 63, 64, 65, 1000, (4 << 20) + 10]) {
      const content = "a".repeat(n)
      project.children.set("hash", new MemoryFile("hash", content))
      const { read } = await request("text", "hash")
      assert.equal(read.sha256, sha(content))
      assert.equal(read.content.length, Math.min(n, 256 << 10))
    }
  })

  await t.test("downloads emit ordered 64 KiB chunks and enforce byte limits before transfer", async () => {
    const start = socket.frames.length
    const result = await request("file", "src/raw")
    assert.deepEqual(result, { type: "result", id: result.id, name: "raw" })
    const chunks = socket.frames.slice(start, -1)
    assert.deepEqual(chunks, [0, 65536, 131072].map(offset => ({
      type: "chunk", id: result.id, data: base64(binary.subarray(offset, offset + 65536)),
    })))
    assert.equal((await request("file", "src/raw", { max_bytes: 50 })).error, "too_large")
    assert.equal(socket.frames.length, start + 5)
  })

  await t.test("create, conditional write, ambiguous patch, literal replacement, mkdir", async () => {
    const path = "new/nested/test"
    const content = base64(source)
    assert.equal((await request("write", path, { content })).error, "not_found")
    assert.deepEqual((await request("write", path, { content, create_dirs: true })).write, {
      path, sha256: sha(source), size_bytes: Buffer.byteLength(source), created: true,
    })
    for (const op of ["write", "patch"]) {
      assert.equal((await request(op, path, { expected_sha256: sha("stale"), content, old_text: "second" })).error, "conflict")
    }
    for (const old_text of ["hello", "missing", ""]) {
      assert.equal((await request("patch", path, { old_text, new_text: "test" })).error, "match")
    }
    const updated = source.replace("second", () => "$&")
    assert.deepEqual((await request("patch", path, { old_text: "second", new_text: "$&", expected_sha256: sha(source) })).write,
      { path, sha256: sha(updated), size_bytes: Buffer.byteLength(updated), created: false })
    assert.equal((await request("text", path)).read.content, updated)
    const concurrent = await Promise.all(["first", "second"].map(value =>
      request("write", path, { content: base64(value), expected_sha256: sha(updated) })))
    assert.equal(concurrent[0].write.created, false)
    assert.equal(concurrent[1].error, "conflict")
    assert.equal((await request("text", path)).read.content, "first")
    assert.equal((await request("write", path, { content: base64(Buffer.alloc((4 << 20) + 1)) })).error, "too_large")
    const mkdir = await request("mkdir", "dir/sub")
    assert.deepEqual(mkdir, { type: "result", id: mkdir.id })
    assert.deepEqual((await request("list", "dir/sub")).entries, [])
  })

  await t.test("bounded recursive search skips ignored trees, invalid UTF-8 and binary", async () => {
    for (const name of [".git", "node_modules", ".ssh"]) project.children.set(name, new Folder(name, { file: "hello" }))
    project.children.set("invalid", new MemoryFile("invalid", Buffer.from([255, ...Buffer.from("hello")])))
    project.children.set("nul", new MemoryFile("nul", "hello\0"))
    const matches = [
      { path: "src/main.txt", line: 1, text: "hello 世界" },
      { path: "src/main.txt", line: 3, text: "hello again" },
      { path: "a", line: 1, text: "hello" },
    ]
    assert.deepEqual((await request("search", ".", { query: "hello" })).matches, matches)
    assert.deepEqual((await request("search", "src", { query: "hello", max_results: 1 })).matches, matches.slice(0, 1))
    assert.deepEqual((await request("search", ".git", { query: "hello" })).matches, [])
  })

  await t.test("rejects unsafe paths and maps filesystem failures without leaking host errors", async () => {
    const protectedPaths = [".ssh", ".aws", ".gnupg", ".kube", ".codex", ".claude", ".grok", ".dsh", ".config/gcloud"]
    for (const dir of protectedPaths) {
      assert.equal((await request("list", dir)).error, "invalid_path", dir)
      assert.equal((await request("text", "nested/" + dir.toUpperCase() + "/key")).error, "invalid_path", dir)
    }
    for (const path of ["yumibot-local/device.json", "yumibot-local/.device-temp"]) {
      assert.equal((await request("text", path)).error, "invalid_path", path)
    }
    for (const path of ["..", "../x", "dir/../x", "/abs", "a\\b", "a\0b", "a//b", "a/", "./x", ".", "", ".ssh/key", "C:/x"]) {
      assert.equal((await request("write", path, { create_dirs: true })).error, "invalid_path", path)
    }
    assert.equal((await request("list", ".", { root_id: "unknown" })).error, "root_not_found")
    assert.equal((await request("text", "missing")).error, "not_found")
    assert.equal((await request("text", "src")).error, "operation_failed")
    project.getFileHandle = async () => { throw new DOMException("host path", "NotAllowedError") }
    const denied = await request("text", "a")
    assert.deepEqual(denied, { type: "result", id: denied.id, error: "permission" })
  })
})

test("browser folder UI", async t => {
  const { bridge, folders, sockets, server, createRoot, find, byName, action, input, press } = await setup(t)
  const { AppShell } = await server.ssrLoadModule("/src/components/layout/AppShell.tsx")
  const { api } = await server.ssrLoadModule("/src/api/client.ts")
  const config = {
    user: { id: "ann", username: "Ann", role: "user" }, sandbox: { state: "paused" },
    policy: { allow_model_selection: false }, model_catalog: [],
  }
  const other = { id: "other", name: "Laptop", platform: "linux", online: true,
    roots: [{ id: "x", name: "app", access_mode: "read_only" }] }
  t.mock.method(api, "workspaces", async () => ({ cloud: [], devices: [other, bridge.getDevice()].filter(Boolean) }))
  t.mock.method(api, "threads", async () => ({ threads: [] }))
  t.mock.method(api, "history", async () => ({ turns: [] }))
  t.mock.method(api, "myUsage", async () => ({}))
  const create = t.mock.method(api, "create", async (_, workspace) => ({
    thread: { id: "local-chat", workspace: { ...workspace, online: true, device_name: "This browser", name: "Notes" } },
  }))
  const send = t.mock.method(api, "send", async () => ({ turn: { turn_id: "t", status: "succeeded" } }))
  const picker = () => byName("Workspace")
  const menu = () => byName("Choose workspace")
  const open = () => action("Open folder…")

  async function mount(t) {
    const root = createRoot(find("#root"))
    t.after(() => act(async () => root.unmount()))
    t.after(() => bridge.disconnect())
    await act(async () => root.render(createElement(AppShell, { config })))
    await press(picker())
  }

  async function sendWithFolder(socket, root_id) {
    const device_id = new URL(socket.url).searchParams.get("device_id")
    await input(byName("Message"), "Review")
    assert.equal(byName("Send").disabled, false)
    await press(byName("Send"))
    assert.deepEqual(create.mock.calls.at(-1).arguments, ["Review", { kind: "local", device_id, root_id }])
    assert.deepEqual(send.mock.calls.at(-1).arguments, ["local-chat", { prompt: "Review" }])
    assert.equal(picker(), null)
  }

  await t.test("cancellation leaves the picker open, success immediately binds the first send", async t => {
    await mount(t)
    assert.equal(menu().textContent, "No workspaceCloudNew folderLocalOpen folder…")
    assert.ok(open().querySelector(".lucide-folder-open"))
    await press(open())
    assert.equal(sockets.length, 0)
    assert.equal(picker().textContent, "No workspace")
    folders.push(new Folder("Notes"))
    await press(open())
    assert.equal(picker().textContent, "Notes")
    assert.equal(menu(), null)
    const [socket] = sockets
    assert.deepEqual(bridge.mountedRoots(), socket.frames[0].roots)
    await sendWithFolder(socket, socket.frames[0].roots[0].id)
  })

  await t.test("a flat list shows each open browser folder once and lets the user reselect one", async t => {
    await mount(t)
    folders.push(new Folder("Notes"), new Folder("Reports"))
    await press(open())
    const socket = sockets.at(-1)
    await press(picker())
    assert.equal(menu().querySelector('[aria-pressed="true"]').textContent, "Notes")
    await press(open())
    assert.equal(picker().textContent, "Reports")
    assert.equal(socket.frames[1].type, "roots")
    await press(picker())
    assert.equal(menu().textContent, "No workspaceCloudNew folderLocalOpen folder…NotesReports")
    assert.equal(menu().querySelectorAll(".lucide-check").length, 1)
    assert.equal(menu().querySelector(".lucide-check").closest("button").textContent, "Reports")
    await press(action("Notes"))
    assert.equal(picker().textContent, "Notes")
    assert.equal(menu(), null)
    await sendWithFolder(socket, socket.frames[0].roots[0].id)
  })
})
