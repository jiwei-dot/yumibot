import { useCallback, useRef, useState } from "react"
import { admin, RequestError } from "@/api/client"
import type { Engine, ModelOption, ProviderCatalog } from "@/api/types"
import { reportError } from "@/lib/utils"
import { useSettings } from "./useSettings"

type Edit = (models: ModelOption[]) => ModelOption[]
type Pending = { edit: Edit; resolve: (saved: boolean) => void }

export function useProviderModels(engine: Engine, reload: () => Promise<void>) {
  const load = useCallback(() => admin.providerModels(engine), [engine])
  const { data, setData, fallback, refresh } = useSettings(load)
  const queue = useRef<Pending[]>([])
  const [error, setError] = useState("")
  const [saving, setSaving] = useState(false)

  // Replay only pending edits over each server response. Never write an optimistic revision.
  async function drain(confirmed: ProviderCatalog) {
    const pending = queue.current
    setSaving(true)
    while (pending.length) {
      const { edit, resolve } = pending[0]
      try {
        const models = edit(confirmed.models)
        const saved = await admin.saveProviderModels({ ...confirmed, models })
        // Preserve row order even if the server groups hidden models separately.
        const order = new Map(models.map((model, index) => [model.id, index]))
        const rank = (model: ModelOption) => order.get(model.id) ?? models.length
        confirmed = { ...saved, models: saved.models.toSorted((a, b) => rank(a) - rank(b)) }
        resolve(true)
        void reload().catch(reportError)
      } catch (cause) {
        if (cause instanceof RequestError && cause.status === 409) {
          for (const item of pending.splice(0)) item.resolve(false)
          setError("Models changed elsewhere. Review the latest list and try again.")
          setData(undefined)
          refresh()
          void reload().catch(reportError)
          break
        }
        resolve(false)
        setError(cause instanceof Error ? cause.message : "Couldn’t save models. Try again.")
      }
      pending.shift()
      setData({ ...confirmed, models: pending.reduce((rows, item) => item.edit(rows), confirmed.models) })
    }
    setSaving(false)
  }

  function update(edit: Edit) {
    if (!data) return Promise.resolve(false)
    setError("")
    return new Promise<boolean>(resolve => {
      queue.current.push({ edit, resolve })
      setData(current => current && { ...current, models: edit(current.models) })
      if (queue.current.length === 1) void drain(data)
    })
  }

  return { models: data?.models, fallback, update, error, saving }
}
