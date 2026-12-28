import { socketURL } from "@/api/events"
import type { LocalDevice, LocalRoot, WorkspaceAccessMode } from "@/api/types"

const maxText = 256 << 10
const maxWrite = 4 << 20
const maxDownload = 16 << 20
const chunkSize = 64 << 10
const encoder = new TextEncoder()
const deviceName = "This browser"

type Directory = FileSystemDirectoryHandle & {
  queryPermission?: (options: { mode: "readwrite" }) => Promise<PermissionState>
  requestPermission?: (options: { mode: "readwrite" }) => Promise<PermissionState>
}
type PickerWindow = Window & {
  showDirectoryPicker?: (options: { mode: "readwrite" }) => Promise<Directory>
}
type Mount = { root: LocalRoot; handle: Directory }
interface Request {
  type: "request"
  id: number
  op: string
  root_id: string
  path?: string
  max_bytes?: number
  content?: string
  expected_sha256?: string
  create_dirs?: boolean
  old_text?: string
  new_text?: string
  query?: string
  max_results?: number
}

class BridgeError extends Error {}

function errorCode(error: unknown) {
  if (error instanceof BridgeError) return error.message
  switch ((error as DOMException)?.name) {
    case "NotFoundError": return "not_found"
    case "NotAllowedError": return "permission"
    default: return "operation_failed"
  }
}

function bounded(value: number | undefined, cap: number) {
  return value && value > 0 ? Math.min(value, cap) : cap
}

const hex = (bytes: Uint8Array) => Array.from(bytes, byte => byte.toString(16).padStart(2, "0")).join("")

// SHA-256 fallback for hosts without SubtleCrypto and files too large for a single digest buffer.
const constants = [
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]
const rotate = (word: number, bits: number) => (word >>> bits) | (word << (32 - bits))

class SHA256 {
  private state = new Uint32Array([0x6a09e667, 0xbb67ae85, 0x3c6ef372, 0xa54ff53a, 0x510e527f, 0x9b05688c, 0x1f83d9ab, 0x5be0cd19])

  // Non-final inputs are always whole 64-byte blocks.
  blocks(bytes: Uint8Array) {
    const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.length)
    const words = new Uint32Array(64)
    for (let offset = 0; offset < bytes.length; offset += 64) {
      let [a, b, c, d, e, f, g, h] = this.state
      for (let i = 0; i < 64; i++) {
        if (i < 16) words[i] = view.getUint32(offset + 4 * i)
        else {
          const x = words[i - 15], y = words[i - 2]
          const s0 = rotate(x, 7) ^ rotate(x, 18) ^ (x >>> 3)
          const s1 = rotate(y, 17) ^ rotate(y, 19) ^ (y >>> 10)
          words[i] = words[i - 16] + s0 + words[i - 7] + s1
        }
        const t1 = h + (rotate(e, 6) ^ rotate(e, 11) ^ rotate(e, 25)) + ((e & f) ^ (~e & g)) + constants[i] + words[i]
        const t2 = (rotate(a, 2) ^ rotate(a, 13) ^ rotate(a, 22)) + ((a & b) ^ (a & c) ^ (b & c))
        h = g; g = f; f = e; e = (d + t1) | 0
        d = c; c = b; b = a; a = (t1 + t2) | 0
      }
      const result = [a, b, c, d, e, f, g, h]
      for (let i = 0; i < 8; i++) this.state[i] += result[i]
    }
  }

  finish(bytes: Uint8Array, size: number) {
    const end = bytes.length - bytes.length % 64
    this.blocks(bytes.subarray(0, end))
    const tail = new Uint8Array(bytes.length - end < 56 ? 64 : 128)
    tail.set(bytes.subarray(end))
    tail[bytes.length - end] = 128
    new DataView(tail.buffer).setBigUint64(tail.length - 8, BigInt(size) * 8n)
    this.blocks(tail)
    return Array.from(this.state, word => word.toString(16).padStart(8, "0")).join("")
  }
}

async function sha256(bytes: Uint8Array<ArrayBuffer>) {
  if (globalThis.crypto?.subtle) return hex(new Uint8Array(await crypto.subtle.digest("SHA-256", bytes)))
  return new SHA256().finish(bytes, bytes.length)
}

function decode(bytes: Uint8Array, decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }), stream = false) {
  if (bytes.includes(0)) throw new BridgeError("binary")
  try {
    return decoder.decode(bytes, { stream })
  } catch {
    throw new BridgeError("binary")
  }
}

// Validate and hash the entire snapshot, even when returning only a UTF-8 prefix.
async function scan(file: File, limit: number) {
  const hash = new SHA256()
  const decoder = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true })
  let content = ""
  for (let start = 0; ; start += maxWrite) {
    const last = start + maxWrite >= file.size
    const part = !start && last ? file : file.slice(start, start + maxWrite)
    const bytes = new Uint8Array(await part.arrayBuffer())
    if (limit) {
      const text = decode(bytes, decoder, !last)
      if (!start) content = bytes.length <= limit && last ? text : decode(bytes.subarray(0, limit), undefined, true)
    }
    if (last) {
      const sha = start ? hash.finish(bytes, file.size) : await sha256(bytes)
      return { content, sha256: sha, size_bytes: file.size, truncated: file.size > limit }
    }
    hash.blocks(bytes)
  }
}

function validPath(root: string, path: string) {
  if (!path || /[\\:\0]/.test(path) || encoder.encode(path).length > 4096) return false
  const parts = [root, ...path.split("/")].map(part => part.toLowerCase())
  return parts.every((part, i) => {
    if (!part || /[. ]$/.test(part) || /^\.(ssh|aws|gnupg|kube|codex|claude|grok|dsh)$/.test(part)) return false
    if (/^(con|prn|aux|nul|conin\$|conout\$|(?:com|lpt)[1-9¹²³]) *($|\.)/.test(part)) return false
    if (parts[i - 1] === ".config" && part === "gcloud") return false
    return parts[i - 1] !== "yumibot-local" || (part !== "device.json" && !part.startsWith(".device-"))
  })
}

async function directory(dir: Directory, parts: string[], create = false, signal?: AbortSignal) {
  for (const part of parts) {
    signal?.throwIfAborted()
    dir = await dir.getDirectoryHandle(part, { create })
  }
  return dir
}

async function list(dir: Directory, root: string, prefix: string) {
  const entries = []
  for await (const child of dir.values()) {
    if (!validPath(root, prefix + child.name)) continue
    const size_bytes = child.kind === "file" ? (await child.getFile()).size : 0
    entries.push({ name: child.name, is_dir: child.kind === "directory", size_bytes })
    if (entries.length === 500) break
  }
  return { entries: entries.sort((a, b) => a.name < b.name ? -1 : a.name > b.name ? 1 : 0) }
}

const ignored = (name: string) => name === ".git" || name === "node_modules"

async function search(dir: Directory, root: string, prefix: string, req: Request, signal: AbortSignal) {
  const matches: { path: string; line: number; text: string }[] = []
  const limit = bounded(req.max_results, 50)
  let files = 1000, entries = 2000
  async function walk(folder: Directory, base: string, depth: number) {
    for await (const child of folder.values()) {
      signal.throwIfAborted()
      if (files <= 0 || entries-- <= 0 || matches.length >= limit) break
      const path = base + child.name
      if (ignored(child.name) || !validPath(root, path)) continue
      if (child.kind === "directory") {
        if (depth < 10) await walk(child, path + "/", depth + 1)
        continue
      }
      files--
      const file = await child.getFile()
      if (file.size > maxText) continue
      try {
        const lines = decode(new Uint8Array(await file.arrayBuffer())).split("\n")
        for (const [i, line] of lines.entries()) {
          if (!line.includes(req.query!)) continue
          const text = decode(encoder.encode(line).subarray(0, 4096), undefined, true)
          matches.push({ path, line: i + 1, text })
          if (matches.length === limit) break
        }
      } catch (error) {
        if (errorCode(error) !== "binary") throw error
      }
    }
  }
  if (!req.query) throw new BridgeError("operation_failed")
  if (!prefix.split("/").some(ignored)) await walk(dir, prefix, 0)
  return { matches }
}

function fromBase64(content: string) {
  if (content.length > 4 * Math.ceil(maxWrite / 3)) throw new BridgeError("too_large")
  const decoded = atob(content)
  if (decoded.length > maxWrite) throw new BridgeError("too_large")
  return Uint8Array.from(decoded, char => char.charCodeAt(0))
}

async function update(mount: Mount, parts: string[], req: Request, signal: AbortSignal) {
  const patch = req.op === "patch"
  const name = parts.pop()!
  let bytes = fromBase64(req.content ?? "")
  const dir = await directory(mount.handle, parts, !patch && req.create_dirs, signal)
  let handle: FileSystemFileHandle
  let created = false
  try {
    handle = await dir.getFileHandle(name)
  } catch (error) {
    if (patch || errorCode(error) !== "not_found") throw error
    signal.throwIfAborted()
    handle = await dir.getFileHandle(name, { create: true })
    created = true
  }
  if (!created && (patch || req.expected_sha256)) {
    const file = await handle.getFile()
    if (patch && file.size > maxWrite) throw new BridgeError("too_large")
    const current = await scan(file, patch ? maxWrite : 0)
    if (req.expected_sha256 && req.expected_sha256.toLowerCase() !== current.sha256) throw new BridgeError("conflict")
    if (patch) {
      const old = req.old_text ?? ""
      const i = current.content.indexOf(old)
      if (!old || i < 0 || i !== current.content.lastIndexOf(old)) throw new BridgeError("match")
      bytes = encoder.encode(current.content.replace(old, () => req.new_text ?? ""))
    }
  }
  if (bytes.length > maxWrite) throw new BridgeError("too_large")
  const sha = await sha256(bytes)
  signal.throwIfAborted()
  const writer = await handle.createWritable()
  try {
    await writer.write(bytes)
    signal.throwIfAborted()
    await writer.close()
  } catch (error) {
    await writer.abort?.().catch(() => {})
    throw error
  }
  return { write: { path: req.path, sha256: sha, size_bytes: bytes.length, created } }
}

async function execute(mount: Mount, req: Request, chunk: (data: string) => void, signal: AbortSignal) {
  const path = req.path ?? ""
  const browsing = req.op === "list" || req.op === "search"
  const atRoot = browsing && (!path || path === ".")
  if (!atRoot && !validPath(mount.root.name, path)) throw new BridgeError("invalid_path")
  const parts = atRoot ? [] : path.split("/")
  if (browsing) {
    const dir = await directory(mount.handle, parts)
    const prefix = atRoot ? "" : path + "/"
    return req.op === "list" ? list(dir, mount.root.name, prefix) : search(dir, mount.root.name, prefix, req, signal)
  }
  if (req.op === "text" || req.op === "file") {
    const name = parts.pop()!
    const dir = await directory(mount.handle, parts)
    const file = await (await dir.getFileHandle(name)).getFile()
    if (req.op === "text") return { read: { path, ...await scan(file, bounded(req.max_bytes, maxText)) } }
    if (file.size > bounded(req.max_bytes, maxDownload)) throw new BridgeError("too_large")
    const bytes = new Uint8Array(await file.arrayBuffer())
    for (let i = 0; i < bytes.length; i += chunkSize) {
      let binary = ""
      for (const byte of bytes.subarray(i, i + chunkSize)) binary += String.fromCharCode(byte)
      chunk(btoa(binary))
    }
    return { name }
  }
  if (mount.root.access_mode !== "read_write") throw new BridgeError("read_only")
  if (req.op === "write" || req.op === "patch") return update(mount, parts, req, signal)
  if (req.op === "mkdir") {
    await directory(mount.handle, parts, true, signal)
    return {}
  }
  throw new BridgeError("protocol")
}

const mounts = new Map<string, Mount>()
const listeners = new Set<() => void>()
let deviceId = ""
let device: LocalDevice | undefined
let socket: WebSocket | undefined
let connecting: Promise<void> | undefined
let closeConnection: (() => void) | undefined
let retryTimer: number | undefined
let retries = 0
let generation = 0
let mutations = Promise.resolve()

function mountedRoots() {
  return Array.from(mounts.values(), ({ root }) => ({ ...root }))
}

function publish(online: boolean) {
  device = mounts.size ? { id: deviceId, name: deviceName, platform: "browser", online, roots: mountedRoots() } : undefined
  for (const listener of listeners) listener()
}

function receive(ws: WebSocket, data: string, pending: Map<number, AbortController>) {
  let frame: Request | { type: "cancel"; id: number }
  try {
    frame = JSON.parse(data)
  } catch {
    return
  }
  if (frame?.type === "cancel") return pending.get(frame.id)?.abort()
  if (frame?.type !== "request" || !Number.isSafeInteger(frame.id) || pending.has(frame.id)) return
  const req = frame
  const controller = new AbortController()
  pending.set(req.id, controller)
  const send = (frame: object) => {
    if (socket === ws && !controller.signal.aborted) ws.send(JSON.stringify({ id: req.id, ...frame }))
  }
  async function reply() {
    try {
      if (controller.signal.aborted) return
      const mount = mounts.get(req.root_id)
      if (!mount) throw new BridgeError("root_not_found")
      const result = await execute(mount, req, data => send({ type: "chunk", data }), controller.signal)
      send({ type: "result", ...result })
    } catch (error) {
      send({ type: "result", error: errorCode(error) })
    } finally {
      pending.delete(req.id)
    }
  }
  // Serialize compare-and-write across overlapping folder handles.
  if (["write", "patch", "mkdir"].includes(req.op)) mutations = mutations.then(reply)
  else void reply()
}

function retry() {
  if (!mounts.size) return
  retryTimer = window.setTimeout(() => {
    if (mounts.size && !socket) void connect().catch(() => {})
  }, Math.min(1000 * 2 ** retries++, 15000))
}

async function announce(ws: WebSocket, hello: boolean) {
  const roots = mountedRoots()
  ws.send(JSON.stringify(hello ? { type: "hello", version: 1, platform: "browser", roots } : { type: "roots", roots }))
  // v1 has no acknowledgement. Drain the outbound queue before the first thread POST.
  const deadline = Date.now() + 10000
  while (socket === ws && ws.bufferedAmount > 0 && Date.now() < deadline) {
    await new Promise(resolve => window.setTimeout(resolve, 10))
  }
  if (socket !== ws || ws.bufferedAmount > 0) throw new Error("Couldn’t share this folder. Please try again.")
  publish(true)
}

async function connect(): Promise<void> {
  if (connecting) return connecting
  if (socket) {
    const ws = socket
    try {
      return await announce(ws, false)
    } catch (error) {
      if (socket === ws) closeConnection?.()
      throw error
    }
  }
  window.clearTimeout(retryTimer)
  const url = socketURL("/api/local/browser-connect?device_id=" + encodeURIComponent(deviceId) + "&name=" + encodeURIComponent(deviceName))
  const ws = new WebSocket(url)
  socket = ws
  connecting = new Promise<void>((resolve, reject) => {
    const pending = new Map<number, AbortController>()
    function close() {
      if (socket !== ws) return
      window.clearTimeout(timeout)
      socket = connecting = closeConnection = undefined
      for (const controller of pending.values()) controller.abort()
      ws.close()
      reject(new Error("Couldn’t connect this folder. Please try again."))
      publish(false)
      retry()
    }
    const timeout = window.setTimeout(close, 10000)
    ws.onmessage = event => { if (socket === ws) receive(ws, event.data, pending) }
    ws.onopen = () => {
      if (socket !== ws) return
      window.clearTimeout(timeout)
      connecting = undefined
      retries = 0
      announce(ws, true).then(resolve, close)
    }
    closeConnection = ws.onerror = ws.onclose = close
  })
  return connecting
}

function disconnect() {
  generation++
  window.clearTimeout(retryTimer)
  retries = 0
  mounts.clear()
  if (closeConnection) closeConnection()
  else if (device) publish(false)
}

const idbName = "yumibot-local-folders"
const idbStore = "state"
type StoredState = { deviceId: string; mounts: { id: string; name: string; handle: Directory }[] }

function openStateDB(): Promise<IDBDatabase | null> {
  if (typeof indexedDB === "undefined") return Promise.resolve(null)
  return new Promise(resolve => {
    try {
      const req = indexedDB.open(idbName, 1)
      req.onupgradeneeded = () => {
        if (!req.result.objectStoreNames.contains(idbStore)) req.result.createObjectStore(idbStore)
      }
      req.onsuccess = () => resolve(req.result)
      req.onerror = () => resolve(null)
    } catch { resolve(null) }
  })
}

async function readStoredState(): Promise<StoredState | null> {
  const db = await openStateDB()
  if (!db) return null
  return new Promise(resolve => {
    try {
      const tx = db.transaction(idbStore, "readonly")
      const req = tx.objectStore(idbStore).get("browser")
      req.onsuccess = () => { db.close(); resolve((req.result as StoredState) ?? null) }
      req.onerror = () => { db.close(); resolve(null) }
    } catch { db.close(); resolve(null) }
  })
}

async function writeStoredState() {
  const db = await openStateDB()
  if (!db) return
  const value: StoredState = {
    deviceId,
    mounts: [...mounts.values()].map(({ root, handle }) => ({ id: root.id, name: root.name, handle })),
  }
  await new Promise<void>(resolve => {
    try {
      const tx = db.transaction(idbStore, "readwrite")
      tx.objectStore(idbStore).put(value, "browser")
      tx.oncomplete = tx.onerror = tx.onabort = () => { db.close(); resolve() }
    } catch { db.close(); resolve() }
  })
}

let hydrated: Promise<void> | undefined
function hydrate() {
  if (hydrated) return hydrated
  hydrated = (async () => {
    const saved = await readStoredState()
    if (!saved?.deviceId) return
    deviceId ||= saved.deviceId
    for (const item of saved.mounts ?? []) {
      if (mounts.has(item.id) || !item.handle) continue
      const perm = await item.handle.queryPermission?.({ mode: "readwrite" }).catch(() => "prompt" as PermissionState)
      if (perm === "granted") {
        mounts.set(item.id, { handle: item.handle, root: { id: item.id, name: item.name, access_mode: "read_write" } })
      }
    }
    if (mounts.size) void connect().catch(() => {})
  })()
  return hydrated
}

async function pickFolder(target?: { deviceId?: string; rootId?: string }) {
  const current = generation
  const browser = window as PickerWindow
  if (!browser.showDirectoryPicker) throw new Error("Folder access isn’t available in this browser.")
  let handle: Directory
  try {
    handle = await browser.showDirectoryPicker({ mode: "readwrite" })
  } catch (error) {
    if ((error as DOMException)?.name === "AbortError") return null
    throw error
  }
  if (typeof indexedDB !== "undefined") await hydrate()
  const { name } = handle
  if (!name.trim() || encoder.encode(name).length > 128 || !validPath(name, name)) {
    throw new Error("Choose a project folder with a shorter, non-reserved name.")
  }
  const permission = await handle.queryPermission?.({ mode: "readwrite" })
  const access_mode: WorkspaceAccessMode = permission && permission !== "granted" ? "read_only" : "read_write"
  if (generation !== current) return null
  if (mounts.size >= 128) throw new Error("Disconnect some folders before opening more.")
  if (!deviceId) deviceId = target?.deviceId || crypto.randomUUID?.() || hex(crypto.getRandomValues(new Uint8Array(16)))
  const id = target?.rootId && (!target.deviceId || target.deviceId === deviceId)
    ? target.rootId : hex(crypto.getRandomValues(new Uint8Array(16)))
  mounts.set(id, { handle, root: { id, name, access_mode } })
  try {
    await connect()
  } catch (error) {
    mounts.delete(id)
    if (generation !== current) return null
    if (!mounts.size) window.clearTimeout(retryTimer)
    publish(false)
    throw error
  }
  if (generation !== current) return null
  void writeStoredState()
  return { device_id: deviceId, device_name: deviceName, root_id: id, name, access_mode }
}

async function reconnectFolder(targetDeviceId?: string, targetRootId?: string) {
  await hydrate()
  if (targetRootId && mounts.has(targetRootId) && socket) return true
  const saved = await readStoredState()
  const match = saved?.mounts?.find(item => item.id === targetRootId)
  if (match?.handle && (!targetDeviceId || saved?.deviceId === targetDeviceId)) {
    const granted = await match.handle.requestPermission?.({ mode: "readwrite" }).catch(() => "denied" as PermissionState)
    if (granted === "granted") {
      deviceId = saved!.deviceId
      mounts.set(match.id, { handle: match.handle, root: { id: match.id, name: match.name, access_mode: "read_write" } })
      await connect()
      void writeStoredState()
      return true
    }
  }
  const picked = await pickFolder({ deviceId: targetDeviceId, rootId: targetRootId })
  return !!picked
}

function endSession() {
  disconnect()
  deviceId = ""
}

if (typeof window !== "undefined" && window.addEventListener) {
  if (typeof (window as PickerWindow).showDirectoryPicker === "function") void hydrate()
  window.addEventListener("session-expired", endSession)
  window.addEventListener("pagehide", disconnect)
  // Explicit sign-out bypasses the API client's session-expired event.
  window.addEventListener("click", event => {
    if (event.target instanceof Element && event.target.closest('button[aria-label="Sign out"]')) endSession()
  }, true)
}

export const browserLocalBridge = {
  isSupported: () => typeof window !== "undefined" && typeof (window as PickerWindow).showDirectoryPicker === "function",
  pickFolder: () => pickFolder(),
  reconnectFolder,
  disconnect,
  mountedRoots,
  getDevice: () => device,
  subscribe(listener: () => void) {
    listeners.add(listener)
    return () => { listeners.delete(listener) }
  },
}
