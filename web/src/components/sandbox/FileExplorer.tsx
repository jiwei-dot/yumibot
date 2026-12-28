import { useEffect, useState } from "react"
import { ChevronRight, Download, File, Folder, MoreHorizontal, RefreshCw } from "lucide-react"
import { api } from "@/api/client"
import type { Directory, WorkspaceRef } from "@/api/types"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { fileSize, reportError } from "@/lib/utils"
import { FilePreview } from "./FilePreview"
import { previewKind } from "./fileTypes"

function Breadcrumbs({ parts, navigate }: { parts: string[]; navigate: (path: string) => void }) {
  const hidden = Math.max(0, parts.length - 2)
  const go = (index: number) => navigate(parts.slice(0, index + 1).join("/"))
  return (
    <nav aria-label="File location" title={["Workspace", ...parts].join("/")} className="flex min-w-0 items-center gap-1">
      <Button variant="ghost" size="sm" className="px-1" onClick={() => navigate(".")}>Workspace</Button>
      {hidden > 0 && <>
        <ChevronRight className="size-3 shrink-0 text-muted-foreground" />
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="ghost" size="icon-xs" aria-label="Parent folders"><MoreHorizontal /></Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="start" className="max-w-60">
            {parts.slice(0, hidden).map((part, index) => (
              <DropdownMenuItem key={index} onSelect={() => go(index)}>
                <span className="truncate">{part}</span>
              </DropdownMenuItem>
            ))}
          </DropdownMenuContent>
        </DropdownMenu>
      </>}
      {parts.slice(hidden).map((part, index) => (
        <span key={index} className="flex min-w-0 items-center gap-1">
          <ChevronRight className="size-3 shrink-0 text-muted-foreground" />
          <Button variant="ghost" size="sm" className="min-w-0 shrink px-1" onClick={() => go(hidden + index)}>
            <span className="truncate">{part}</span>
          </Button>
        </span>
      ))}
    </nav>
  )
}

interface Props { workspace?: WorkspaceRef }

export function FileExplorer({ workspace }: Props) {
  const notice = workspace?.kind === "none"
    ? "This chat has no workspace. Start a chat with a Cloud or Local workspace to browse files."
    : workspace?.kind === "local" && !workspace.online
      ? "Local device is offline. Reconnect yumibot-local to browse files." : null
  if (notice) return <p role="status" className="p-5 text-sm text-muted-foreground">{notice}</p>

  // Remount before fetching so even the first request in the next workspace starts at its root.
  const key = JSON.stringify([workspace?.kind, workspace?.id, workspace?.device_id, workspace?.root_id])
  return <DirectoryBrowser key={key} workspace={workspace} />
}

function DirectoryBrowser({ workspace: scope }: Props) {
  // The key owns scope changes. Thread status refreshes should leave the folder and scroll position intact.
  const [workspace] = useState(scope)
  const [path, setPath] = useState(".")
  const [preview, setPreview] = useState<string>()
  const [dir, setDir] = useState<Directory>()
  const [revision, setRevision] = useState(0)
  const [failed, setFailed] = useState(false)
  const parts = path === "." ? [] : path.split("/")

  useEffect(() => {
    let current = true
    setDir(undefined)
    setFailed(false)
    api.files(path, workspace).then(data => { if (current) setDir(data) }).catch(error => {
      if (!current) return
      setFailed(true)
      reportError(error)
    })
    return () => { current = false }
  }, [path, revision, workspace])

  return (
    <div className="mt-3 flex min-h-0 flex-1 flex-col border-t border-border/60 text-sm">
      <div className="flex h-11 shrink-0 items-center justify-between gap-2 px-2">
        <Breadcrumbs parts={parts} navigate={setPath} />
        <Button variant="ghost" size="icon-sm" aria-label="Refresh files" onClick={() => setRevision(n => n + 1)}>
          <RefreshCw />
        </Button>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto px-2 pb-2">
        {!dir?.entries?.length && <p className="py-4 text-center text-muted-foreground">
          {failed ? "Couldn’t load this folder." : dir ? "This folder is empty." : "Loading files…"}
        </p>}
        {dir?.entries?.map(entry => {
          const location = [...parts, entry.name].join("/")
          return entry.is_dir ? (
            <Button key={entry.name} variant="ghost" className="h-9 w-full justify-start font-normal sm:h-9 has-[>svg]:px-2"
              onClick={() => setPath(location)}>
              <Folder className="text-muted-foreground" />
              <span className="flex-1 truncate text-left" title={entry.name}>{entry.name}</span>
              <ChevronRight className="text-muted-foreground" />
            </Button>
          ) : (
            <div key={entry.name} className="flex h-9 items-center gap-2 rounded-lg pl-2 hover:bg-muted">
              {previewKind(location) ? (
                <Button variant="ghost" size="sm" className="min-w-0 flex-1 justify-start gap-2 px-0 font-normal has-[>svg]:px-0"
                  onClick={() => setPreview(location)}>
                  <File className="text-muted-foreground" />
                  <span className="truncate" title={entry.name}>{entry.name}</span>
                </Button>
              ) : <>
                <File className="size-4 shrink-0 text-muted-foreground" />
                <span className="flex-1 truncate" title={entry.name}>{entry.name}</span>
              </>}
              <span className="shrink-0 text-xs text-muted-foreground tabular-nums">{fileSize(entry.size_bytes)}</span>
              <Button asChild variant="ghost" size="icon-sm" className="text-muted-foreground">
                <a href={api.download(location, workspace)} download={entry.name} aria-label={`Download ${entry.name}`}><Download /></a>
              </Button>
            </div>
          )
        })}
      </div>
      {preview && <FilePreview workspace={workspace} path={preview} close={() => setPreview(undefined)} />}
    </div>
  )
}
