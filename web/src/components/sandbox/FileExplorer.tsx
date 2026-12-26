import { useEffect, useState } from "react"
import { ChevronRight, Download, File, Folder, RefreshCw } from "lucide-react"
import { api } from "@/api/client"
import type { Directory } from "@/api/types"
import { Button } from "@/components/ui/button"
import { fileSize, reportError } from "@/lib/utils"

export function FileExplorer() {
  const [path, setPath] = useState(".")
  const [dir, setDir] = useState<Directory>()
  const [revision, setRevision] = useState(0)
  const [failed, setFailed] = useState(false)
  const parts = path.split("/").filter(part => part && part !== ".")

  useEffect(() => {
    let current = true
    setDir(undefined)
    setFailed(false)
    api.files(path).then(data => { if (current) setDir(data) }).catch(error => {
      if (!current) return
      setFailed(true)
      reportError(error)
    })
    return () => { current = false }
  }, [path, revision])

  return (
    <div className="flex h-full flex-col text-sm">
      <div className="flex items-center justify-between gap-2 border-b pb-2">
        <nav aria-label="File location" className="flex flex-wrap items-center gap-1 break-all">
          <button className="hover:underline" onClick={() => setPath(".")}>Workspace</button>
          {parts.map((part, index) => (
            <span key={index} className="inline-flex min-w-0 items-center gap-1">
              <ChevronRight className="size-3 shrink-0 text-muted-foreground" />
              <button className="hover:underline" onClick={() => setPath(parts.slice(0, index + 1).join("/"))}>{part}</button>
            </span>
          ))}
        </nav>
        <Button variant="ghost" size="icon-sm" aria-label="Refresh files" onClick={() => setRevision(n => n + 1)}>
          <RefreshCw />
        </Button>
      </div>
      <div className="flex-1 overflow-y-auto pt-2">
        {!dir?.entries?.length && <p className="py-8 text-center text-muted-foreground">
          {failed ? "Couldn’t load this folder." : dir ? "This folder is empty." : "Loading files…"}
        </p>}
        {dir?.entries?.map(entry => {
          const location = [...parts, entry.name].join("/")
          const row = "flex w-full items-center gap-3 rounded-lg p-3 text-left hover:bg-muted"
          return entry.is_dir ? (
            <button key={entry.name} className={row} onClick={() => setPath(location)}>
              <Folder className="size-4 shrink-0 text-brand" />
              <span className="flex-1 truncate">{entry.name}</span>
              <ChevronRight className="size-4 text-muted-foreground" />
            </button>
          ) : (
            <a key={entry.name} className={row} href={api.download(location)} download={entry.name}>
              <File className="size-4 shrink-0 text-muted-foreground" />
              <span className="flex-1 truncate">{entry.name}</span>
              <span className="text-xs text-muted-foreground">{fileSize(entry.size_bytes)}</span>
              <Download className="size-4" />
            </a>
          )
        })}
      </div>
    </div>
  )
}
