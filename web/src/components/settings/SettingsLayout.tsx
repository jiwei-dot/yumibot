import { createContext, useContext, useEffect, useRef, type ReactNode } from "react"
import { Label } from "@/components/ui/label"
import { cn } from "@/lib/utils"
import type { Destination } from "./settingsRegistry"

export const SearchDestination = createContext<Destination>({ tab: "General" })

// The row may arrive after a request or after its disclosure opens.
export function useSearchTarget<T extends HTMLElement>(target?: string) {
  const destination = useContext(SearchDestination)
  const ref = useRef<T>(null)
  useEffect(() => {
    if (!target || destination.target !== target || !ref.current) return
    ref.current.focus({ preventScroll: true })
    ref.current.scrollIntoView?.({ block: "nearest", inline: "nearest" })
  }, [destination, target])
  return ref
}

export function SettingsPage({ children }: { children: ReactNode }) {
  return <div data-slot="settings-page" className="mx-auto flex w-full max-w-4xl flex-col gap-8 px-5 pt-6 pb-12 sm:px-6">
    {children}
  </div>
}

interface Setting {
  title: ReactNode
  description?: ReactNode
  target?: string
}

export function SettingsSection({ title, description, action, children, target }: Setting & {
  action?: ReactNode
  children: ReactNode
}) {
  const ref = useSearchTarget<HTMLElement>(target)
  return (
    <section data-slot="settings-section" ref={ref} tabIndex={target ? -1 : undefined} className="min-w-0 scroll-my-3 rounded-xl outline-none focus:ring-2 focus:ring-ring/40">
      <header className="mb-2.5 flex min-h-7 items-center justify-between gap-2 px-3 sm:px-4">
        <div>
          <h2 className="text-base font-semibold">{title}</h2>
          {description && <p className="mt-1 text-xs leading-[18px] text-muted-foreground">{description}</p>}
        </div>
        {action}
      </header>
      {children}
    </section>
  )
}

export function SettingsGroup({ children, variant, className }: {
  children: ReactNode
  variant?: "flat"
  className?: string
}) {
  return <div data-slot="settings-group" className={cn(
    "min-w-0 divide-y divide-border/50 rounded-xl border border-border/60 bg-card/40 shadow-xs/5",
    variant === "flat" && "border-transparent bg-transparent shadow-none", className
  )}>{children}</div>
}

interface RowProps extends Setting {
  htmlFor?: string
  control: ReactNode
}

export function SettingsRow({ title, description, htmlFor, control, target }: RowProps) {
  const ref = useSearchTarget<HTMLDivElement>(target)
  return (
    <div data-slot="settings-row" ref={ref} tabIndex={target ? -1 : undefined}
      className="@container/row scroll-my-2 px-3 py-3 outline-none focus:rounded-lg focus:bg-primary/5 focus:ring-2 focus:ring-ring/40 sm:px-4">
      <div className="flex flex-wrap items-center justify-between gap-2 @min-[32rem]/row:grid @min-[32rem]/row:grid-cols-[minmax(0,1fr)_auto] @min-[32rem]/row:items-center @min-[32rem]/row:gap-8">
        <div className="min-w-0 flex-[1_1_10rem] space-y-0.5 wrap-anywhere">
          {htmlFor ? <Label htmlFor={htmlFor} className="text-sm leading-5">{title}</Label>
            : <div className="text-sm font-medium">{title}</div>}
          {description && <div className="text-xs leading-[18px] text-muted-foreground">{description}</div>}
        </div>
        <div className="min-w-0 max-w-full">{control}</div>
      </div>
    </div>
  )
}
