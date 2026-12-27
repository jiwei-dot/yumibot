import type { ReactNode } from "react"
import { Button } from "@/components/ui/button"
import { useSaveFeedback } from "./SaveFeedback"

interface Props {
  children: ReactNode
  dirty: boolean
  action?: string
  save: () => Promise<void>
  reset: () => void
  inherit?: () => Promise<void>
}

export function SettingsForm({ children, dirty, action = "Apply changes", save, reset, inherit }: Props) {
  const { busy, commit, feedback, clear } = useSaveFeedback()
  return (
    <form onSubmit={e => {
      e.preventDefault()
      if (dirty) void commit(save)
    }}>
      <fieldset disabled={busy} className="flex min-w-0 flex-col gap-8">
        {children}
        <div className="-mt-6 flex min-h-5 flex-wrap items-center justify-end gap-2 px-3 sm:px-4">
          {feedback}
          {inherit && <Button type="button" variant="ghost" onClick={() => commit(inherit)}>Reset to defaults</Button>}
          {dirty && <>
            <Button type="button" variant="ghost" onClick={() => { reset(); clear() }}>Reset</Button>
            <Button type="submit">{action}</Button>
          </>}
        </div>
      </fieldset>
    </form>
  )
}
