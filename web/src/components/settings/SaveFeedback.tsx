import { useEffect, useState } from "react"
import { reportError } from "@/lib/utils"

type Status = "Saving…" | "Saved" | "Not saved" | ""

export function useSaveFeedback() {
  const [status, setStatus] = useState<Status>("")
  const busy = status === "Saving…"
  useEffect(() => {
    if (status !== "Saved") return
    const timer = window.setTimeout(() => setStatus(""), 2000)
    return () => window.clearTimeout(timer)
  }, [status])

  async function commit(save: () => Promise<void>) {
    if (busy) return
    setStatus("Saving…")
    try {
      await save()
      setStatus("Saved")
    } catch (error) {
      setStatus("Not saved")
      reportError(error)
    }
  }

  const feedback = <span role="status" className="text-xs font-normal whitespace-nowrap text-muted-foreground">
    {status}
  </span>
  return { busy, commit, feedback, clear: () => setStatus("") }
}
