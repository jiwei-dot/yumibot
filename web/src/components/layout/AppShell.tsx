import { lazy, Suspense, useEffect, useState } from "react"
import { Group, Panel, Separator } from "react-resizable-panels"
import { Monitor, PanelLeft } from "lucide-react"
import { api } from "@/api/client"
import type { Bootstrap, Thread } from "@/api/types"
import { ChatThread } from "@/components/chat/ChatThread"
import { CloudPanel } from "@/components/sandbox/CloudPanel"
import { Button } from "@/components/ui/button"
import { Sheet, SheetContent, SheetTitle } from "@/components/ui/sheet"
import { reportError } from "@/lib/utils"
import { Sidebar } from "./Sidebar"

const AdminDrawer = lazy(() => import("@/components/admin/AdminDrawer"))
const wide = matchMedia("(min-width: 1024px)")

interface Props {
  config: Bootstrap
  reload: () => Promise<void>
  logout: () => void
}

export function AppShell({ config, reload, logout }: Props) {
  const [desktop, setDesktop] = useState(wide.matches)
  const [sidebar, setSidebar] = useState(wide.matches)
  const [cloud, setCloud] = useState(false)
  const [settingsOpen, setSettingsOpen] = useState(false)
  const [threads, setThreads] = useState<Thread[]>()
  // Creating a chat on first upload keeps the draft mounted. Explicit navigation resets it.
  const [{ id: current, key }, setSelection] = useState<{ id?: string; key: number }>({ key: 0 })
  const selected = threads?.find(item => item.id === current)

  useEffect(() => {
    function resize() { setDesktop(wide.matches); setSidebar(wide.matches) }
    wide.addEventListener("change", resize)
    return () => wide.removeEventListener("change", resize)
  }, [])

  useEffect(() => {
    let live = true
    api.threads().then(({ threads }) => {
      if (!live) return
      setThreads(threads ?? [])
      setSelection(prev => prev.key ? prev : { key: 0, id: threads?.[0]?.id })
    }).catch(error => { if (live) { setThreads([]); reportError(error) } })
    return () => { live = false }
  }, [])

  function select(id?: string) {
    if (!desktop) setSidebar(false)
    if (id === current && id) return
    setSelection(prev => ({ id, key: prev.key + 1 }))
  }

  async function remove(id: string) {
    await api.remove(id)
    setThreads(prev => prev?.filter(thread => thread.id !== id))
    if (current === id) select()
  }

  function openSettings() {
    if (!desktop) setSidebar(false)
    setSettingsOpen(true)
  }

  const nav = <Sidebar user={config.user} threads={threads ?? []} current={current}
    select={select} remove={remove} logout={logout} openSettings={openSettings} />
  const computer = <CloudPanel initial={config.sandbox} close={() => setCloud(false)} />

  return (
    <div className="flex h-dvh overflow-hidden">
      {desktop ? sidebar && <div className="w-60 shrink-0 border-r">{nav}</div> : (
        <Sheet open={sidebar} onOpenChange={setSidebar}>
          <SheetContent side="left" aria-describedby={undefined} className="w-72"
            onCloseAutoFocus={e => { if (settingsOpen) e.preventDefault() }}>
            <SheetTitle className="sr-only">Chats</SheetTitle>{nav}
          </SheetContent>
        </Sheet>
      )}
      <Group orientation="horizontal" className="min-w-0 flex-1">
        <Panel id="chat" minSize={desktop ? 350 : 0}>
          <main className="flex h-full flex-col">
            <header className="flex h-16 shrink-0 items-center gap-2 px-4">
              <Button variant="ghost" size="icon-sm" aria-label="Toggle sidebar" aria-expanded={sidebar}
                onClick={() => setSidebar(!sidebar)}><PanelLeft /></Button>
              <span className="truncate text-sm font-medium">{selected?.title || "New chat"}</span>
              <Button className="ml-auto rounded-full" variant={cloud ? "secondary" : "outline"} size="sm"
                aria-expanded={cloud} aria-label="Cloud computer" onClick={() => setCloud(!cloud)}>
                <Monitor /><span className="hidden sm:inline">Computer</span>
              </Button>
            </header>
            {threads && <ChatThread key={key} id={current} config={config} onCreated={thread => {
              setThreads(prev => [thread, ...(prev ?? [])])
              setSelection(prev => prev.key === key ? { key, id: thread.id } : prev)
            }} />}
          </main>
        </Panel>
        {desktop && cloud && <Separator className="w-px bg-border hover:bg-brand focus-visible:bg-brand" />}
        {desktop && cloud && <Panel id="computer" minSize={330} defaultSize="45%">{computer}</Panel>}
      </Group>
      {!desktop && <Sheet open={cloud} onOpenChange={setCloud}>
        <SheetContent showCloseButton={false} aria-describedby={undefined} className="w-full sm:max-w-2xl">
          <SheetTitle className="sr-only">Cloud computer</SheetTitle>{computer}
        </SheetContent>
      </Sheet>}
      {config.user.role === "admin" && settingsOpen && <Suspense>
        <AdminDrawer close={() => setSettingsOpen(false)} reload={reload} />
      </Suspense>}
    </div>
  )
}
