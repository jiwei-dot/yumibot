import { useEffect, useRef, useState, useSyncExternalStore } from "react"
import { Check, Cloud, Folder, FolderMinus, FolderOpen, Laptop, Plus } from "lucide-react"
import { api } from "@/api/client"
import type { WorkspaceRef } from "@/api/types"
import { useSettings } from "@/components/settings/useSettings"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { browserLocalBridge } from "@/lib/browserLocalBridge"
import { cn, reportError } from "@/lib/utils"
import { noWorkspace, workspaceLabel } from "./workspaces"

interface Options {
  value: WorkspaceRef
  choose: (workspace: WorkspaceRef) => void
}

function folderName(value: WorkspaceRef) {
  if (value.kind === "none") return "No workspace"
  return value.name || (value.kind === "local" ? "Local folder" : "Cloud folder")
}

export function WorkspacePicker({ value, choose }: Partial<Options>) {
  const [open, setOpen] = useState(false)
  // Legacy chats without an explicit binding still have their default workspace.
  const current = value ?? (choose ? noWorkspace : undefined)
  const Icon = current?.kind === "local" ? Laptop : current?.kind === "none" ? FolderMinus : Cloud
  const label = current ? folderName(current) : workspaceLabel()
  const content = <><Icon className="size-3.5" /><span className="truncate">{label}</span></>
  const style = "inline-flex h-7 min-w-0 max-w-[45%] items-center gap-1.5 rounded-lg px-2 text-xs text-muted-foreground sm:h-7"
  if (!choose) return <span title={label} className={cn(style, "bg-muted/60")}>{content}</span>
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button variant="ghost" type="button" size="sm" className={style}
          aria-label="Workspace" title={label}>{content}</Button>
      </PopoverTrigger>
      <PopoverContent side="top" align="start" sideOffset={8} collisionPadding={10} aria-label="Choose workspace"
        className="max-h-[min(28rem,var(--radix-popover-content-available-height))] w-[min(21rem,calc(100vw-20px))] overflow-auto rounded-xl p-1.5 shadow-lg">
        <WorkspaceOptions value={value ?? noWorkspace} choose={next => { choose(next); setOpen(false) }} />
      </PopoverContent>
    </Popover>
  )
}

const row = "w-full justify-start gap-2 px-2 text-xs font-normal aria-pressed:bg-accent"
const heading = "mt-1 border-t px-2 pt-3 pb-1 text-xs font-medium text-muted-foreground"
const note = "p-2 text-xs text-muted-foreground"

function Choice({ value, choose, folder }: Options & { folder: WorkspaceRef }) {
  const Icon = folder.kind === "local" ? Laptop : folder.kind === "cloud" ? Folder : FolderMinus
  const selected = value.kind === folder.kind && (folder.kind === "local"
    ? value.device_id === folder.device_id && value.root_id === folder.root_id
    : value.id === folder.id)
  return (
    <Button type="button" variant="ghost" size="sm" className={row} aria-pressed={selected} onClick={() => choose(folder)}>
      <Icon /><span className="truncate">{folderName(folder)}</span>{selected && <Check className="ml-auto" />}
    </Button>
  )
}

function WorkspaceOptions(props: Options) {
  const { data, refresh, loading } = useSettings(api.workspaces)
  const browser = useSyncExternalStore(browserLocalBridge.subscribe, browserLocalBridge.getDevice)
  const browsers = data?.devices?.filter(d => d.platform === "browser" && d.online && d.id !== browser?.id) ?? []
  if (browser?.online) browsers.unshift(browser)
  const [name, setName] = useState("")
  const [adding, setAdding] = useState(false)
  const [busy, setBusy] = useState(false)
  const live = useRef(false)
  useEffect(() => {
    live.current = true
    return () => { live.current = false }
  }, [])

  async function add(kind: "cloud" | "local") {
    if (busy || (kind === "cloud" && !name.trim())) return
    setBusy(true)
    try {
      if (kind === "local") {
        const root = await browserLocalBridge.pickFolder()
        if (live.current && root) props.choose({ kind, ...root, online: true })
      } else {
        const { workspace } = await api.createCloudWorkspace(name.trim())
        if (live.current) props.choose({ kind, id: workspace.id, name: workspace.name })
      }
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  return (
    <fieldset disabled={busy} className="min-w-0">
      <Choice {...props} folder={noWorkspace} />
      <h3 className={heading}>Cloud</h3>
      {adding ? (
        <div className="flex gap-1 p-1">
          <Input autoFocus aria-label="Cloud folder name" placeholder="Folder name" value={name}
            onChange={e => setName(e.target.value)} onKeyDown={e => {
              if (e.key !== "Enter" || e.nativeEvent.isComposing) return
              e.preventDefault()
              void add("cloud")
            }} />
          <Button type="button" size="sm" onClick={() => add("cloud")} disabled={!name.trim() || busy}>Create</Button>
        </div>
      ) : <Button type="button" variant="ghost" size="sm" className={row} onClick={() => setAdding(true)}>
        <Plus />New folder
      </Button>}
      {loading && <p role="status" className={note}>Loading folders…</p>}
      {!loading && !data && <Button type="button" variant="ghost" size="sm" className={row} onClick={refresh}>
        Retry loading folders
      </Button>}
      {data?.cloud?.map(({ id, name }) => (
        <Choice key={id} {...props} folder={{ kind: "cloud", id, name }} />
      ))}
      <h3 className={heading}>Local</h3>
      {browserLocalBridge.isSupported() ? <>
        <Button type="button" variant="ghost" size="sm" className={row} onClick={() => add("local")}>
          <FolderOpen />Open folder…
        </Button>
        {browsers.map(device => device.roots?.map(root => (
          <Choice key={root.id} {...props} folder={{ kind: "local", device_id: device.id, device_name: device.name,
            root_id: root.id, name: root.name, online: true, access_mode: root.access_mode }} />
        )))}
      </> : <p className={note}>Local folders require Chrome or Edge</p>}
    </fieldset>
  )
}
