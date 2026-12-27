import { useState, type FormEvent } from "react"
import type { Engine, ModelOption } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"

interface Props {
  engine: Engine
  models: ModelOption[]
  add: (model: ModelOption) => Promise<boolean>
  close: () => void
}

export function AddCustomModel({ engine, models, add, close }: Props) {
  const [error, setError] = useState("")
  const [busy, setBusy] = useState(false)

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy) return
    const fields = new FormData(event.currentTarget)
    const id = String(fields.get("id")).trim()
    const name = String(fields.get("name")).trim()
    if (!id || [...id].length > 128 || /^-|[:\p{White_Space}\p{Cc}]/u.test(id)) {
      setError("Use 1–128 characters with no spaces, control characters, colons or leading hyphen.")
      return
    }
    if (engine === "antigravity" && !/^[a-zA-Z0-9._-]+$/.test(id)) {
      setError("Antigravity IDs can only contain letters, numbers, periods, underscores and hyphens.")
      return
    }
    if (models.some(model => model.id === id)) {
      setError("This model ID already exists.")
      return
    }
    setBusy(true)
    if (await add({ id, name: name || id, custom: true })) close()
    else setBusy(false)
  }

  return (
    <form data-escape-cancel className="space-y-2" onSubmit={submit} onChange={() => setError("")}
      onKeyDown={event => {
        if (event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) return
        if (event.key === "Escape" && !busy) close()
        if (event.key === "Enter" && event.target instanceof HTMLInputElement) {
          event.preventDefault()
          event.currentTarget.requestSubmit()
        }
      }}>
      <div className="flex flex-wrap gap-2">
        <Input autoFocus name="id" aria-label="Model ID" placeholder="Model ID" className="flex-[1_1_10rem]"
          aria-invalid={!!error} disabled={busy} autoComplete="off" spellCheck={false} />
        <Input name="name" aria-label="Display name" placeholder="Display name (optional)" disabled={busy}
          className="flex-[1_1_10rem]" />
        <div className="ml-auto flex gap-1">
          <Button type="button" variant="ghost" size="sm" disabled={busy} onClick={close}>Cancel</Button>
          <Button size="sm" disabled={busy}>Add model</Button>
        </div>
      </div>
      {error && <p role="alert" className="text-xs text-destructive">{error}</p>}
    </form>
  )
}
