import { useEffect, useRef, useState, useSyncExternalStore } from "react"
import { Check, Cloud, FolderMinus, FolderOpen, Laptop, Plus } from "lucide-react"
import { api } from "@/api/client"
import type { WorkspaceRef } from "@/api/types"
import { useWorkspaceBridge } from "@/components/layout/WorkspaceBridge"
import { useSettings } from "@/components/settings/useSettings"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { browserLocalBridge } from "@/lib/browserLocalBridge"
import { cn, reportError } from "@/lib/utils"
import { noWorkspace, workspaceLabel } from "./workspaces"

interface Options {
  value?: WorkspaceRef
  choose: (workspace: WorkspaceRef) => void
  connect: () => void
}

export function WorkspacePicker({ value, choose }: Partial<Pick<Options, "value" | "choose">>) {
  const trigger = useRef<HTMLButtonElement>(null)
  const bridge = useWorkspaceBridge()
  const [open, setOpen] = useState(false)
  const Icon = value?.kind === "local" ? Laptop : value?.kind === "none" ? FolderMinus : Cloud
  const label = workspaceLabel(value)
  const content = <><Icon className="size-3.5" /><span className="truncate">{label}</span></>
  const style = "inline-flex h-7 min-w-0 max-w-[45%] items-center gap-1.5 rounded-lg px-2 text-xs text-muted-foreground sm:h-7"
  if (!choose) return <span title={label} className={cn(style, "bg-muted/60")}>{content}</span>
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button ref={trigger} variant="ghost" type="button" size="sm" className={style}
          aria-label="Workspace" title={label}>{content}</Button>
      </PopoverTrigger>
      <PopoverContent side="top" align="start" sideOffset={8} collisionPadding={10} aria-label="Choose workspace"
        className="max-h-[min(28rem,var(--radix-popover-content-available-height))] w-[min(21rem,calc(100vw-20px))] overflow-auto rounded-xl p-1.5 shadow-lg">
        <WorkspaceOptions value={value} choose={next => { choose(next); setOpen(false) }}
          connect={() => { setOpen(false); bridge.openDevices?.(trigger.current ?? undefined) }} />
      </PopoverContent>
    </Popover>
  )
}

const row = "w-full justify-start gap-2 px-2 text-xs font-normal aria-pressed:bg-accent"
const heading = "mt-1 border-t px-2 pt-3 pb-1 text-xs font-medium text-muted-foreground"

function WorkspaceOptions({ value, choose, connect }: Options) {
  const { data, refresh, loading } = useSettings(api.workspaces)
  const browser = useSyncExternalStore(browserLocalBridge.subscribe, browserLocalBridge.getDevice)
  const devices = data?.devices?.filter(device => device.id !== browser?.id) ?? []
  if (browser) devices.unshift(browser)
  const [name, setName] = useState("")
  const [adding, setAdding] = useState(false)
  const [busy, setBusy] = useState(false)
  const live = useRef(false)
  useEffect(() => {
    live.current = true
    return () => { live.current = false }
  }, [])

  async function openFolder() {
    setBusy(true)
    try {
      const root = await browserLocalBridge.pickFolder()
      if (live.current && root) choose({ kind: "local", ...root, online: true })
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  async function create() {
    if (!name.trim() || busy) return
    setBusy(true)
    try {
      const { workspace } = await api.createCloudWorkspace(name.trim())
      if (live.current) choose({ kind: "cloud", id: workspace.id, name: workspace.name })
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  return (
    <fieldset disabled={busy} className="min-w-0">
      <Button type="button" variant="ghost" size="sm" className={row} aria-pressed={value?.kind === "none"}
        onClick={() => choose(noWorkspace)}>
        <FolderMinus />No workspace{value?.kind === "none" && <Check className="ml-auto" />}
      </Button>
      {!data && !loading ? <Button type="button" variant="ghost" size="sm" onClick={refresh}>Retry loading workspaces</Button>
        : !data && <p role="status" className="p-2 text-xs text-muted-foreground">Loading workspaces…</p>}
      <h3 className={heading}>Cloud workspaces</h3>
      {data?.cloud?.map(({ id, name }) => (
        <Button key={id} type="button" variant="ghost" size="sm" className={row} aria-pressed={value?.id === id}
          onClick={() => choose({ kind: "cloud", id, name })}>
          <Cloud /><span className="truncate">{name}</span>{value?.id === id && <Check className="ml-auto" />}
        </Button>
      ))}
      {adding ? (
        <div className="flex gap-1 p-1">
          <Input autoFocus aria-label="Cloud workspace name" placeholder="Workspace name" value={name}
            onChange={e => setName(e.target.value)} onKeyDown={e => {
              if (e.key !== "Enter" || e.nativeEvent.isComposing) return
              e.preventDefault()
              void create()
            }} />
          <Button type="button" size="sm" onClick={create} disabled={!name.trim() || busy}>Create</Button>
        </div>
      ) : <Button type="button" variant="ghost" size="sm" className={row} onClick={() => setAdding(true)}>
        <Plus />New cloud workspace
      </Button>}
      <h3 className={heading}>Local workspaces</h3>
      {browserLocalBridge.isSupported() && (
        <Button type="button" variant="ghost" size="sm" aria-label="Open local folder…" onClick={openFolder}
          className={cn(row, "h-auto py-2 text-left")}>
          <FolderOpen className="text-primary" />
          <span className="grid gap-0.5">
            <span className="font-medium">Open local folder…</span>
            <span className="text-muted-foreground">Pick a folder on this computer</span>
          </span>
        </Button>
      )}
      {devices.map(device => (
        <div key={device.id}>
          <div className="flex items-center gap-2 px-2 py-1 text-xs">
            <span className={cn("size-1.5 shrink-0 rounded-full", device.online ? "bg-primary" : "bg-muted-foreground/50")} />
            <span className="truncate">{device.name}</span>
            <span className="ml-auto text-muted-foreground">{device.online ? "Online" : "Offline"}</span>
          </div>
          {device.roots?.map(root => {
            const selected = device.id === value?.device_id && root.id === value.root_id
            return (
              <Button key={root.id} type="button" variant="ghost" size="sm" className={row}
                disabled={!device.online} aria-pressed={selected} aria-label={`${device.name} · ${root.name}`}
                onClick={() => choose({ kind: "local", device_id: device.id, device_name: device.name,
                  root_id: root.id, name: root.name, online: device.online, access_mode: root.access_mode })}>
                <Laptop /><span className="truncate">{root.name}</span>{selected && <Check />}
                <Badge variant="outline" className="ml-auto text-[10px]">{root.access_mode === "read_write" ? "RW" : "RO"}</Badge>
              </Button>
            )
          })}
        </div>
      ))}
      <Button type="button" variant="ghost" size="sm" className={row} onClick={connect}>
        <Laptop />Background CLI devices…
      </Button>
    </fieldset>
  )
}
