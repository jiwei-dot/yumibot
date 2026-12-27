import { StrictMode, useEffect, useRef, useState } from "react"
import { createRoot } from "react-dom/client"
import { Orbit } from "lucide-react"
import { api } from "@/api/client"
import type { Bootstrap } from "@/api/types"
import { AuthScreen } from "@/components/auth/AuthScreen"
import { AppShell } from "@/components/layout/AppShell"
import { ThemeProvider } from "@/components/layout/Theme"
import { TooltipProvider } from "@/components/ui/tooltip"
import { Button } from "@/components/ui/button"
import { reportError } from "@/lib/utils"
import "./styles/globals.css"

function App() {
  const [config, setConfig] = useState<Bootstrap | null>()
  const [failed, setFailed] = useState(false)

  // Model and account saves can finish while an earlier bootstrap is in flight.
  const generation = useRef(0)
  async function reload() {
    const request = ++generation.current
    const next = await api.bootstrap()
    if (request === generation.current) setConfig(next)
  }

  function expire() {
    generation.current++
    setConfig(null)
  }

  useEffect(() => {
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
  return <AppShell config={config} reload={reload} logout={() => api.logout().then(expire).catch(reportError)} />
}

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <ThemeProvider><TooltipProvider><App /></TooltipProvider></ThemeProvider>
  </StrictMode>
)
