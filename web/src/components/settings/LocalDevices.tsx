import { useContext, useEffect, useState, useSyncExternalStore } from "react"
import { Copy, FolderOpen, RefreshCw } from "lucide-react"
import { api } from "@/api/client"
import type { CloudWorkspace, LocalDevice, PairingTokenResponse } from "@/api/types"
import { useWorkspaceBridge } from "@/components/layout/WorkspaceBridge"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Confirm } from "@/components/ui/confirm"
import { Input } from "@/components/ui/input"
import { browserLocalBridge } from "@/lib/browserLocalBridge"
import { localTime } from "@/lib/usage"
import { reportError } from "@/lib/utils"
import { SearchDestination, SettingsGroup, SettingsRow, SettingsSection } from "./SettingsLayout"
import { useSettings } from "./useSettings"

function PairComputer() {
  const [name, setName] = useState("")
  const [busy, setBusy] = useState(false)
  const [pair, setPair] = useState<Pick<PairingTokenResponse, "command" | "expires_at">>()
  const [copied, setCopied] = useState(false)

  useEffect(() => {
    if (!pair) return
    const timer = window.setTimeout(() => setPair(undefined), Date.parse(pair.expires_at) - Date.now())
    return () => window.clearTimeout(timer)
  }, [pair])

  async function generate() {
    setBusy(true)
    setCopied(false)
    setPair(undefined)
    try {
      const { command, expires_at } = await api.createPairingToken(name.trim() || undefined)
      if (!(Date.parse(expires_at) > Date.now())) throw new Error("Pairing command expired. Generate a new one.")
      setPair({ command, expires_at })
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  async function copy() {
    if (!pair || Date.parse(pair.expires_at) <= Date.now()) return setPair(undefined)
    try {
      await navigator.clipboard.writeText(pair.command)
      setCopied(true)
    } catch {
      reportError(new Error("Couldn’t copy the command. Select it and copy manually."))
    }
  }

  return (
    <SettingsSection title="Connect a computer" target="pair"
      description="Run the one-time command on the computer that will share its folders. Keep it private.">
      <SettingsGroup>
        <SettingsRow title="Device name" htmlFor="device-name" control={
          <div className="flex flex-wrap gap-2">
            <Input id="device-name" aria-label="Device name" placeholder="Optional" className="w-40"
              value={name} onChange={event => setName(event.target.value)} />
            <Button size="sm" disabled={busy} onClick={generate}>Generate pairing command</Button>
          </div>
        } />
        {pair && Date.parse(pair.expires_at) > Date.now() && (
          <SettingsRow title={<code className="select-all font-mono text-xs">{pair.command}</code>}
            description={<>Expires <time dateTime={pair.expires_at}>{localTime(pair.expires_at)}</time></>}
            control={<Button size="sm" variant="outline" onClick={copy}><Copy />{copied ? "Copied" : "Copy"}</Button>} />
        )}
      </SettingsGroup>
    </SettingsSection>
  )
}

function Computer({ device, revoke }: { device: LocalDevice; revoke: () => Promise<void> }) {
  return (
    <SettingsRow title={<span className="flex flex-wrap items-center gap-2">
      {device.name}
      <Badge variant={device.online ? "secondary" : "outline"}>{device.online ? "Online" : "Offline"}</Badge>
    </span>} description={<>
      {[device.platform, "Last seen " + (localTime(device.last_seen_at) ?? "unknown")].filter(Boolean).join(" · ")}
      <ul className="mt-1 space-y-1">
        {device.roots?.map(root => <li key={root.id}>
          {root.name} · {root.access_mode === "read_write" ? "Read/Write" : "Read-only"}
        </li>)}
        {!device.roots?.length && <li>No folders mounted.</li>}
      </ul>
    </>} control={
      <Confirm title={`Revoke access for ${device.name}?`} action="Revoke" onConfirm={revoke}
        description="This computer will disconnect. Pair it again to restore access to its folders.">
        <Button size="sm" variant="outline">Revoke</Button>
      </Confirm>
    } />
  )
}

function CloudRow({ workspace, changed }: { workspace?: CloudWorkspace; changed: () => void }) {
  const [editing, setEditing] = useState(!workspace)
  const [name, setName] = useState(workspace?.name ?? "")
  const [busy, setBusy] = useState(false)

  async function save() {
    if (!name.trim() || busy) return
    setBusy(true)
    try {
      if (workspace) await api.renameCloudWorkspace(workspace.id, name.trim())
      else await api.createCloudWorkspace(name.trim())
      setEditing(!workspace)
      setName("")
      changed()
    } catch (error) {
      reportError(error)
    } finally {
      setBusy(false)
    }
  }

  if (workspace && !editing) return (
    <SettingsRow title={workspace.name} control={<div className="flex gap-1">
      <Button size="sm" variant="ghost" onClick={() => { setName(workspace.name); setEditing(true) }}>Rename</Button>
      <Confirm title={`Delete ${workspace.name}?`} action="Delete" description="This will remove the cloud workspace and its files."
        onConfirm={async () => { await api.deleteCloudWorkspace(workspace.id); changed() }}>
        <Button size="sm" variant="ghost" className="text-destructive">Delete</Button>
      </Confirm>
    </div>} />
  )
  return (
    <SettingsRow title={workspace ? "Rename workspace" : "New cloud workspace"} control={
      <div className="flex flex-wrap gap-2">
        <Input className="w-44" aria-label={workspace ? "Rename workspace" : "Cloud workspace name"}
          value={name} placeholder="Workspace name" onChange={event => setName(event.target.value)} />
        <Button size="sm" variant="outline" disabled={busy || !name.trim()} onClick={save}>{workspace ? "Save" : "Create"}</Button>
        {workspace && <Button size="sm" variant="ghost" disabled={busy} onClick={() => setEditing(false)}>Cancel</Button>}
      </div>
    } />
  )
}

export function LocalDevices() {
  const { data, refresh, refreshing, fallback, setData } = useSettings(api.workspaces)
  const { reconcileActivity } = useWorkspaceBridge()
  const { target } = useContext(SearchDestination)
  const browser = useSyncExternalStore(browserLocalBridge.subscribe, browserLocalBridge.getDevice)
  const [opening, setOpening] = useState(false)
  if (!data) return fallback
  const devices = data.devices?.filter(device => device.id !== browser?.id) ?? []

  function changed() {
    refresh()
    reconcileActivity()
  }

  async function openFolder() {
    setOpening(true)
    try {
      if (await browserLocalBridge.pickFolder()) changed()
    } catch (error) {
      reportError(error)
    } finally {
      setOpening(false)
    }
  }

  return (
    <>
      {browserLocalBridge.isSupported() && (
        <SettingsSection title="This browser" description="Keep this tab open to share the folders you choose.">
          <SettingsGroup>
            <SettingsRow title={browser ? (browser.online ? "Online" : "Reconnecting…") : "Choose a folder on this computer"}
              description={browser?.roots?.map(root => <div key={root.id}>
                {root.name} · {root.access_mode === "read_write" ? "Read/Write" : "Read-only"}
              </div>)} control={<div className="flex flex-wrap gap-2">
                <Button size="sm" disabled={opening} onClick={openFolder}><FolderOpen />Open local folder in this browser</Button>
                {browser && <Button size="sm" variant="outline" onClick={() => { browserLocalBridge.disconnect(); changed() }}>
                  Disconnect
                </Button>}
              </div>} />
          </SettingsGroup>
        </SettingsSection>
      )}
      <details open={target === "pair"}>
        <summary className="cursor-pointer px-3 py-2 text-sm font-medium">Advanced: background CLI connection</summary>
        <PairComputer key={JSON.stringify(devices.map(device => device.id).sort())} />
      </details>
      <SettingsSection title="Connected computers" target="computers"
        action={<Button size="sm" variant="outline" disabled={refreshing} onClick={changed}><RefreshCw />Refresh</Button>}>
        <SettingsGroup>
          {!devices.length && <SettingsRow title="No computers connected yet." control={null} />}
          {devices.map(device => <Computer key={device.id} device={device} revoke={async () => {
            await api.revokeLocalDevice(device.id)
            setData(prev => prev && { ...prev, devices: prev.devices.filter(item => item.id !== device.id) })
            changed()
          }} />)}
        </SettingsGroup>
      </SettingsSection>
      <SettingsSection title="Cloud workspaces" target="cloud">
        <SettingsGroup>
          {data.cloud?.map(workspace => <CloudRow key={workspace.id} workspace={workspace} changed={changed} />)}
          <CloudRow changed={changed} />
        </SettingsGroup>
      </SettingsSection>
    </>
  )
}
