import { api } from "@/api/client"

const workspacePrefixes = [
  /^sandbox:\/+workspace\/+/i,
  /^sandbox:\/+/i,
  /^sandbox:/i,
  /^file:\/\/\/workspace\/+/i,
  /^\/workspace\/+/i,
]

export function resolveWorkspacePath(raw: string, allowRelative = false): string | null {
  const trimmed = raw.trim()
  if (!trimmed) return null
  const clean = trimmed.split(/[?#]/, 1)[0]
  let rel: string | null = null
  for (const prefix of workspacePrefixes) {
    if (prefix.test(clean)) {
      rel = clean.replace(prefix, "")
      break
    }
  }
  if (rel === null) {
    if (clean.startsWith("./")) {
      rel = clean.slice(2)
    } else if (allowRelative && !clean.startsWith("/") && !/^[a-z][a-z0-9+.-]*:/i.test(clean)) {
      rel = clean
    } else {
      return null
    }
  }
  try {
    rel = decodeURIComponent(rel)
  } catch {
    return null
  }
  const parts = rel.replaceAll("\\", "/").split("/").filter(Boolean)
  if (!parts.length || parts.some(part => part === "." || part === "..")) return null
  return parts.join("/")
}

interface MarkdownNode {
  type?: string
  url?: string
  children?: MarkdownNode[]
}

function rewrite(node: MarkdownNode) {
  if (node.type === "image" && typeof node.url === "string") {
    const rel = resolveWorkspacePath(node.url, true)
    if (rel) node.url = api.preview(rel)
  } else if (node.type === "link" && typeof node.url === "string") {
    const rel = resolveWorkspacePath(node.url, false)
    if (rel) node.url = api.download(rel)
  }
  if (Array.isArray(node.children)) {
    for (const child of node.children) rewrite(child)
  }
}

export function remarkSandboxLinks() {
  return (tree: MarkdownNode) => { rewrite(tree) }
}

// Only recover paths from our own URLs, never from another host's query string.
export function workspaceApiPath(url: string, action: "preview" | "download") {
  if (!url.startsWith(`/api/sandbox/${action}?`)) return null
  return new URLSearchParams(url.slice(url.indexOf("?") + 1)).get("path")
}
