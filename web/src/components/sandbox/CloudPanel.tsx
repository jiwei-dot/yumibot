import { lazy, Suspense, useEffect, useState } from "react"
import { Folder, Monitor, Moon, Power, RotateCcw, X } from "lucide-react"
import { api } from "@/api/client"
import type { Sandbox } from "@/api/types"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Confirm } from "@/components/ui/confirm"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { cn, reportError } from "@/lib/utils"
import { FileExplorer } from "./FileExplorer"

const VncCanvas = lazy(() => import("./VncCanvas"))

export function CloudPanel({ initial, close }: { initial: Sandbox; close: () => void }) {
  const [sandbox, setSandbox] = useState(initial)
  const [busy, setBusy] = useState(false)
  const running = sandbox.state === "running"

  useEffect(() => {
    if (busy) return
    let current = true
    const check = () => api.sandbox().then(data => { if (current) setSandbox(data) }).catch(reportError)
    void check()
    const timer = window.setInterval(check, 30000)
    return () => { current = false; clearInterval(timer) }
  }, [busy])

  async function change(action: "wake" | "reset") {
    setBusy(true)
    try {
      await api[action]()
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="flex h-full flex-col gap-4 p-4" aria-label="Cloud computer">
      <div className="flex items-center gap-2">
        <h2 className="text-sm font-medium">Cloud computer</h2>
        <Badge variant="secondary" className="capitalize">
          <span className={cn("size-1.5 rounded-full bg-muted-foreground", running && "bg-emerald-500")} />
          {sandbox.state}
        </Badge>
        <Button className="ml-auto" variant="ghost" size="icon-sm" aria-label="Close computer" onClick={close}><X /></Button>
      </div>
      <Tabs defaultValue="desktop" className="min-h-0 flex-1 gap-4">
        <div className="flex flex-wrap items-center justify-between gap-1">
          <TabsList>
            <TabsTrigger value="desktop"><Monitor /> Desktop</TabsTrigger>
            <TabsTrigger value="files"><Folder /> Files</TabsTrigger>
          </TabsList>
          <Confirm title="Reset your computer?" description="Active work will be interrupted. Download anything you need to keep first."
            action="Reset" onConfirm={() => change("reset")}>
            <Button variant="ghost" size="sm" disabled={busy}><RotateCcw /> Reset</Button>
          </Confirm>
        </div>
        <TabsContent value="desktop" className="min-h-0">
          {running && !busy ? (
            <Suspense fallback={<p className="text-sm">Opening desktop…</p>}><VncCanvas /></Suspense>
          ) : (
            <div className="flex h-full flex-col items-center justify-center gap-4 rounded-xl bg-muted">
              <Moon className="size-6 text-muted-foreground" />
              {busy ? <span className="text-sm">Just a moment…</span> :
                <Button onClick={() => change("wake").catch(reportError)}><Power /> Wake</Button>}
            </div>
          )}
        </TabsContent>
        <TabsContent value="files" className="min-h-0"><FileExplorer /></TabsContent>
      </Tabs>
    </section>
  )
}
