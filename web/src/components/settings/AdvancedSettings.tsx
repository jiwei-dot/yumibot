import { useContext, useEffect, useState, type ReactNode } from "react"
import { ChevronRight } from "lucide-react"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { SearchDestination, useSearchTarget } from "./SettingsLayout"

export function AdvancedSettings({ title = "Advanced", target, children, keepMounted, focusTrigger }: {
  title?: ReactNode
  target?: string
  keepMounted?: boolean
  focusTrigger?: boolean
  children: ReactNode
}) {
  const trigger = useSearchTarget<HTMLButtonElement>(focusTrigger ? target : undefined)
  const destination = useContext(SearchDestination)
  const [open, setOpen] = useState(!!target && destination.target === target)
  useEffect(() => {
    if (target && destination.target === target) setOpen(true)
  }, [destination, target])

  return (
    <Collapsible data-slot="settings-disclosure" open={open} onOpenChange={setOpen}>
      <CollapsibleTrigger ref={trigger} className="group flex h-10 w-full items-center gap-2 rounded-lg px-3 text-xs font-medium text-muted-foreground outline-none hover:text-foreground focus:ring-2 focus:ring-ring/50 sm:px-4">
        <ChevronRight className="size-3.5 transition-transform group-data-[state=open]:rotate-90" />
        {title}
      </CollapsibleTrigger>
      <CollapsibleContent forceMount={keepMounted || undefined} onInvalid={() => setOpen(true)} className="data-[state=closed]:hidden">
        {children}
      </CollapsibleContent>
    </Collapsible>
  )
}
