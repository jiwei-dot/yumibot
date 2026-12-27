import { useEffect, useState } from "react"
import { api } from "@/api/client"
import type { Sandbox } from "@/api/types"
import { reportError } from "@/lib/utils"

type Action = "wake" | "reset"

export function useSandboxSession(initial: Sandbox, open: boolean) {
  const [sandbox, setSandbox] = useState(initial)
  const [busy, setBusy] = useState<Action>()

  useEffect(() => {
    if (busy) return
    let current = true
    async function check() {
      if (document.hidden) return
      try {
        const data = await api.sandbox()
        if (current) setSandbox(data)
      } catch (error) {
        if (current && open) reportError(error)
      }
    }
    if (open) void check()
    const timer = window.setInterval(check, 30000)
    document.addEventListener("visibilitychange", check)
    return () => {
      current = false
      window.clearInterval(timer)
      document.removeEventListener("visibilitychange", check)
    }
  }, [open, busy])

  async function change(action: Action, disconnected?: Promise<void>) {
    setBusy(action)
    try {
      if (disconnected) await disconnected
      await api[action]()
    } finally {
      setBusy(undefined)
    }
  }

  return {
    state: sandbox.state, running: sandbox.state === "running", busy,
    wake: () => change("wake").catch(reportError),
    reset: (disconnected: Promise<void>) => change("reset", disconnected),
  }
}
