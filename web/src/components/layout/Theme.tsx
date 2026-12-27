import { createContext, useContext, useLayoutEffect, useState, type ReactNode } from "react"
import { Monitor, Moon, Sun } from "lucide-react"
import { Toaster } from "sonner"
import { Button } from "@/components/ui/button"

const nextMode = { system: "light", light: "dark", dark: "system" } as const
type Mode = keyof typeof nextMode
const icons = { system: Monitor, light: Sun, dark: Moon }
const storageKey = "yumibot.theme"
const Theme = createContext<{ mode: Mode; cycle: () => void }>({ mode: "system", cycle: () => {} })

function initialMode(): Mode {
  try {
    const stored = localStorage.getItem(storageKey)
    return stored === "dark" || stored === "light" ? stored : "system"
  } catch {
    return "system"
  }
}

export function ThemeProvider({ children }: { children: ReactNode }) {
  const [mode, setMode] = useState(initialMode)

  useLayoutEffect(() => {
    const scheme = matchMedia("(prefers-color-scheme: dark)")
    function sync() {
      document.documentElement.classList.toggle("dark", mode === "dark" || (mode === "system" && scheme.matches))
    }
    sync()
    scheme.addEventListener("change", sync)
    return () => scheme.removeEventListener("change", sync)
  }, [mode])

  function cycle() {
    const next = nextMode[mode]
    setMode(next)
    try { localStorage.setItem(storageKey, next) } catch { /* Keep the preference for this session. */ }
  }

  return <Theme value={{ mode, cycle }}>{children}<Toaster theme={mode} /></Theme>
}

export function ThemeButton() {
  const { mode, cycle } = useContext(Theme)
  const Icon = icons[mode]
  const label = `Theme: ${mode}. Switch to ${nextMode[mode]}`
  return (
    <Button size="icon-sm" variant="ghost" title={label} aria-label={label} onClick={cycle}>
      <Icon className="size-3.5" />
    </Button>
  )
}
