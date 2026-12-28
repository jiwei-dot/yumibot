import { lazy, Suspense, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react"
import { FolderOpen, Monitor, PanelLeft } from "lucide-react"
import { api } from "@/api/client"
import type { Bootstrap } from "@/api/types"
import { ChatThread } from "@/components/chat/ChatThread"
import { noWorkspace } from "@/components/chat/workspaces"
import type { Tab } from "@/components/settings/settingsRegistry"
import { DesktopWorkspace } from "@/components/sandbox/DesktopWorkspace"
import { FilesDrawer } from "@/components/sandbox/FilesDrawer"
import { useWorkspace } from "@/components/sandbox/useWorkspace"
import { Button } from "@/components/ui/button"
import { Sheet, SheetContent, SheetTitle } from "@/components/ui/sheet"
import { Sidebar, useThreadActivity } from "./Sidebar"
import { ThreadSearch } from "./ThreadSearch"
import { WorkspaceBridgeContext } from "./WorkspaceBridge"

const AdminSettings = lazy(() => import("@/components/admin/AdminSettings"))
const wide = matchMedia("(min-width: 1024px)")

interface Props {
  config: Bootstrap
  reload: () => Promise<void>
  logout: () => void
}

export function AppShell({ config, reload, logout }: Props) {
  const [desktop, setDesktop] = useState(wide.matches)
  const [sidebar, setSidebar] = useState(wide.matches)
  const { workspace, bridge, drawer } = useWorkspace()
  const [running, setRunning] = useState(config.sandbox.state === "running")
  const [searchOpen, setSearchOpen] = useState(false)
  const [settingsOpen, setSettingsOpen] = useState(false)
  const [initialSection, setInitialSection] = useState<Tab>()
  const afterSheet = useRef<"settings" | "search" | null>(null)
  const returnFocus = useRef<HTMLElement | null>(null)
  const sidebarToggle = useRef<HTMLButtonElement>(null)
  const { threads, current, key, draftWorkspace, setSelection, change, reportActivity, reconcileActivity } = useThreadActivity()
  const selected = threads?.find(item => item.id === current)
  const activeWorkspace = selected ? selected.workspace : draftWorkspace ?? noWorkspace

  useEffect(() => {
    if (selected?.workspace?.kind !== "local") return
    const refresh = () => { if (!document.hidden) void reconcileActivity() }
    const timer = window.setInterval(refresh, 15_000)
    window.addEventListener("focus", refresh)
    return () => {
      window.clearInterval(timer)
      window.removeEventListener("focus", refresh)
    }
  }, [selected?.workspace?.kind, reconcileActivity])

  useEffect(() => {
    function resize() { setDesktop(wide.matches); setSidebar(wide.matches) }
    wide.addEventListener("change", resize)
    return () => wide.removeEventListener("change", resize)
  }, [])

  function select(id?: string) {
    if (!desktop) setSidebar(false)
    if (id === current && id) return
    setSelection(prev => ({ id, key: prev.key + 1 }))
  }

  async function remove(id: string) {
    await api.remove(id)
    change(id)
    if (current === id) select()
  }

  useLayoutEffect(() => {
    if (!settingsOpen && returnFocus.current) {
      const target = returnFocus.current
      returnFocus.current = null
      if (target.isConnected && target !== document.body) target.focus()
      else sidebarToggle.current?.focus()
    }
  }, [settingsOpen])

  useEffect(() => {
    function shortcut(event: KeyboardEvent) {
      if (event.defaultPrevented || event.isComposing || event.repeat) return
      if (!(event.metaKey || event.ctrlKey) || event.altKey || event.shiftKey) return
      const search = event.key.toLowerCase() === "k"
      if (!search && event.key !== ",") return
      if (drawer.open || searchOpen || (search && settingsOpen)) return
      // Radix owns Escape and the focus stack for all nested layers.
      if (document.querySelector('[role="dialog"]:not([data-slot="settings-shell"],[data-chat-sidebar]), [role="alertdialog"], [role="listbox"], [role="menu"]')) return
      event.preventDefault()
      if (search) openSearch()
      else if (settingsOpen) setSettingsOpen(false)
      else openSettings()
    }
    window.addEventListener("keydown", shortcut, true)
    return () => window.removeEventListener("keydown", shortcut, true)
  }, [settingsOpen, desktop, sidebar, drawer.open, searchOpen])

  function openSearch() {
    if (!desktop && sidebar) {
      afterSheet.current = "search"
      setSidebar(false)
    } else setSearchOpen(true)
  }

  const openSettings = useCallback((section?: Tab, trigger?: HTMLElement) => {
    setInitialSection(section)
    returnFocus.current = trigger ?? document.activeElement as HTMLElement
    if (!desktop && sidebar) {
      afterSheet.current = "settings"
      setSidebar(false)
    } else setSettingsOpen(true)
  }, [desktop, sidebar])

  const context = useMemo(() => ({
    ...bridge, activeWorkspace, reportActivity, reconcileActivity,
    openDevices: (trigger?: HTMLElement) => openSettings("Local devices", trigger),
  }), [bridge, activeWorkspace, reportActivity, reconcileActivity, openSettings])

  const nav = <Sidebar user={config.user} threads={threads ?? []} current={current}
    select={select} remove={remove} openSearch={openSearch} logout={logout} openSettings={() => openSettings()} />

  return (
    <WorkspaceBridgeContext.Provider value={context}>
      {searchOpen && <ThreadSearch threads={threads ?? []} select={select} close={() => setSearchOpen(false)} />}
      <FilesDrawer {...drawer} workspace={activeWorkspace} />
      <DesktopWorkspace {...workspace} initial={config.sandbox} onRunningChange={setRunning} />
      {settingsOpen && <Suspense fallback={<p role="status" className="fixed inset-0 z-50 bg-background/60 p-6 text-muted-foreground">Loading settings…</p>}>
        <AdminSettings user={config.user} initialSection={initialSection} allowSelection={config.policy.allow_model_selection}
          close={() => setSettingsOpen(false)} reload={reload} />
      </Suspense>}
      {/* Preserve drafts, uploads and the live conversation beneath the Settings dialog. */}
      <div className="flex h-dvh overflow-hidden [--text-sm:0.8125rem]">
        {desktop ? sidebar && <div className="w-60 shrink-0 border-r">{nav}</div> : (
          <Sheet open={sidebar} onOpenChange={setSidebar}>
            <SheetContent data-chat-sidebar="" side="left" aria-describedby={undefined} className="w-72"
              onCloseAutoFocus={e => {
                if (!afterSheet.current) return
                e.preventDefault()
                const target = afterSheet.current
                afterSheet.current = null
                if (target === "settings") setSettingsOpen(true)
                else {
                  sidebarToggle.current?.focus()
                  setSearchOpen(true)
                }
              }}>
              <SheetTitle className="sr-only">Chats</SheetTitle>{nav}
            </SheetContent>
          </Sheet>
        )}
        <main className="flex min-w-0 flex-1 flex-col">
          <header className="flex h-12 shrink-0 items-center gap-2 px-3">
            <Button ref={sidebarToggle} variant="ghost" size="icon-sm" aria-label="Toggle sidebar" aria-expanded={sidebar}
              onClick={() => setSidebar(!sidebar)}><PanelLeft /></Button>
            <span className="truncate font-medium">{selected?.title || "New chat"}</span>
            <Button className="ml-auto" variant="ghost" size="sm" aria-label="Files" aria-expanded={drawer.open}
              onClick={bridge.openFiles}><FolderOpen /><span className="hidden sm:inline">Files</span></Button>
            <Button variant="ghost" size="sm" aria-label="Desktop" aria-expanded={workspace.mode === "theater"}
              onClick={() => bridge.openDesktop()}>
              <Monitor /><span className="hidden sm:inline">Desktop</span>
              {(running || workspace.mode === "pip") &&
                <span aria-label="Desktop live" className="size-1.5 rounded-full bg-primary motion-safe:animate-pulse" />}
            </Button>
          </header>
          {threads && <ChatThread key={key} id={current} config={config} openUsage={trigger => openSettings("Usage & limits", trigger)}
            onWorkspaceChange={value => setSelection(prev => prev.key === key && !prev.id ? { ...prev, draftWorkspace: value } : prev)}
            openProviders={trigger => openSettings("Providers", trigger)} onCreated={thread => {
              change(thread.id, thread)
              // Creating a chat on first upload keeps the draft mounted.
              setSelection(prev => prev.key === key ? { key, id: thread.id } : prev)
            }} />}
        </main>
      </div>
    </WorkspaceBridgeContext.Provider>
  )
}
