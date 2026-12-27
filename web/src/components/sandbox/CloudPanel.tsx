import { useEffect, useState } from "react"
import { api } from "@/api/client"
import type { Sandbox } from "@/api/types"
import { Dialog } from "@/components/ui/dialog"
import { reportError } from "@/lib/utils"
import { CloudToolbar } from "./CloudToolbar"
import { DesktopDialog } from "./DesktopDialog"
import { FileExplorer } from "./FileExplorer"
import { useVnc } from "./useVnc"
import { VncCanvas } from "./VncCanvas"

export function CloudPanel({ initial, close }: { initial: Sandbox; close: () => void }) {
  const [sandbox, setSandbox] = useState(initial)
  const [busy, setBusy] = useState<"wake" | "reset">()
  const running = sandbox.state === "running"
  const vnc = useVnc(running && !busy)

  useEffect(() => {
    if (busy) return
    let current = true
    const check = () => api.sandbox().then(data => { if (current) setSandbox(data) }).catch(reportError)
    void check()
    const timer = window.setInterval(check, 30000)
    return () => { current = false; window.clearInterval(timer) }
  }, [busy])

  async function change(action: "wake" | "reset") {
    setBusy(action)
    try {
      await api[action]()
    } finally {
      setBusy(undefined)
    }
  }

  const stage = { vnc, running, busy, wake: () => change("wake").catch(reportError) }
  return (
    <section className="flex h-full min-h-0 flex-col" aria-label="Cloud computer">
      <Dialog onOpenChange={open => { if (!open) vnc.control(false) }}>
        <CloudToolbar state={sandbox.state} vnc={vnc} busy={!!busy} reset={() => change("reset")} close={close} />
        <div className="shrink-0 px-3 pt-3">
          <VncCanvas {...stage} />
        </div>
        <DesktopDialog state={sandbox.state} stage={stage} />
      </Dialog>
      <FileExplorer />
    </section>
  )
}
