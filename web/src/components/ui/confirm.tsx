import { useState, type ReactElement, type RefObject } from "react"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "./dialog"
import { Button } from "./button"
import { reportError } from "@/lib/utils"

interface Props {
  title: string
  description: string
  action: string
  onConfirm: () => Promise<void>
}

type Trigger = { children: ReactElement } | {
  open: boolean
  onOpenChange: (open: boolean) => void
  returnFocus: RefObject<HTMLElement | null>
}

export function Confirm({ title, description, action, onConfirm, ...trigger }: Props & Trigger) {
  const [localOpen, setLocalOpen] = useState(false)
  const [open, setOpen] = "open" in trigger ? [trigger.open, trigger.onOpenChange] : [localOpen, setLocalOpen]
  const [busy, setBusy] = useState(false)

  return (
    <Dialog open={open} onOpenChange={value => { if (!busy) setOpen(value) }}>
      {"children" in trigger && <DialogTrigger asChild>{trigger.children}</DialogTrigger>}
      <DialogContent showCloseButton={false} onCloseAutoFocus={event => {
        if ("returnFocus" in trigger) {
          event.preventDefault()
          trigger.returnFocus.current?.focus()
        }
      }}>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{description}</DialogDescription>
        </DialogHeader>
        <DialogFooter>
          <Button variant="outline" disabled={busy} onClick={() => setOpen(false)}>Cancel</Button>
          <Button variant="destructive" disabled={busy} onClick={async () => {
            setBusy(true)
            try {
              await onConfirm()
              setOpen(false)
            } catch (error) {
              reportError(error)
            } finally {
              setBusy(false)
            }
          }}>{action}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
