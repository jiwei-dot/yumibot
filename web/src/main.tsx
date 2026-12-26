import { StrictMode, useEffect, useState } from "react"
import { createRoot } from "react-dom/client"
import { Toaster } from "sonner"
import { Orbit } from "lucide-react"
import { api } from "@/api/client"
import type { Bootstrap } from "@/api/types"
import { AuthScreen } from "@/components/auth/AuthScreen"
import { AppShell } from "@/components/layout/AppShell"
import { TooltipProvider } from "@/components/ui/tooltip"
import { Button } from "@/components/ui/button"
import { reportError } from "@/lib/utils"
import "./styles/globals.css"

const scheme = matchMedia("(prefers-color-scheme: dark)")
function syncTheme() { document.documentElement.classList.toggle("dark", scheme.matches) }
scheme.addEventListener("change", syncTheme)
syncTheme()

function App() {
  const [config, setConfig] = useState<Bootstrap | null>()
  const [failed, setFailed] = useState(false)

  async function reload() {
    setConfig(await api.bootstrap())
  }

  useEffect(() => {
    const expire = () => setConfig(null)
    window.addEventListener("session-expired", expire)
    void reload().catch(() => setFailed(true))
    return () => window.removeEventListener("session-expired", expire)
  }, [])

  if (config === undefined) return (
    <main className="grid min-h-dvh place-content-center">
      {failed ? <Button onClick={() => reload().catch(reportError)}>Try connecting again</Button> :
        <Orbit aria-label="Connecting" className="animate-pulse text-brand" />}
    </main>
  )
  if (!config) return <AuthScreen onSuccess={reload} />
  return <AppShell config={config} reload={reload} logout={() => api.logout().then(() => setConfig(null)).catch(reportError)} />
}

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <TooltipProvider><App /><Toaster theme="system" /></TooltipProvider>
  </StrictMode>
)
