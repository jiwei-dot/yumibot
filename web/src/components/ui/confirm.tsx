import { useState, type ReactElement } from "react"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "./dialog"
import { Button } from "./button"
import { reportError } from "@/lib/utils"

interface Props {
  title: string
  description: string
  action: string
  onConfirm: () => Promise<void>
  children: ReactElement
}

export function Confirm({ title, description, action, children, onConfirm }: Props) {
  const [open, setOpen] = useState(false)
  const [busy, setBusy] = useState(false)

  return (
    <Dialog open={open} onOpenChange={value => { if (!busy) setOpen(value) }}>
      <DialogTrigger asChild>{children}</DialogTrigger>
      <DialogContent showCloseButton={false}>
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
