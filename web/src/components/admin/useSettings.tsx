import { useEffect, useState } from "react"
import { Button } from "@/components/ui/button"
import { reportError } from "@/lib/utils"

export function useSettings<T>(load: () => Promise<T>) {
  const [data, setData] = useState<T>()
  const [attempt, setAttempt] = useState(0)
  const [failed, setFailed] = useState(false)
  const [refreshing, setRefreshing] = useState(false)

  useEffect(() => {
    let live = true
    load().then(result => { if (live) setData(result) })
      .catch(error => {
        if (!live) return
        setFailed(true)
        if (attempt) reportError(error)
      })
      .finally(() => { if (live) setRefreshing(false) })
    return () => { live = false }
  }, [load, attempt])

  function refresh() {
    setRefreshing(data !== undefined)
    setFailed(false)
    setAttempt(n => n + 1)
  }

  const fallback = failed ? (
    <div role="alert" className="flex items-center gap-3 text-sm text-muted-foreground">
      Couldn’t load settings.
      <Button size="sm" variant="outline" onClick={refresh}>Try again</Button>
    </div>
  ) : <p role="status" className="text-muted-foreground">Loading…</p>

  return { data, setData, refresh, refreshing, loading: data === undefined && !failed, fallback }
}
