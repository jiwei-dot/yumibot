import type { ReactNode } from "react"
import { Card } from "@/components/ui/card"
import { Label } from "@/components/ui/label"

interface Setting {
  title: ReactNode
  description?: ReactNode
}

export function SettingSection({ title, description, children }: Setting & { children: ReactNode }) {
  return (
    <section className="min-w-0 space-y-3">
      <header className="space-y-1">
        <h3 className="font-semibold tracking-tight">{title}</h3>
        {description && <p className="text-sm text-muted-foreground">{description}</p>}
      </header>
      <Card className="gap-0 divide-y py-0 shadow-xs">{children}</Card>
    </section>
  )
}

interface RowProps extends Setting {
  htmlFor?: string
  control: ReactNode
}

export function SettingRow({ title, description, htmlFor, control }: RowProps) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-x-5 gap-y-3 px-4 py-4 text-sm sm:px-5">
      <div className="min-w-0 flex-[1_1_10rem] space-y-1 wrap-anywhere">
        {htmlFor ? <Label htmlFor={htmlFor} className="leading-5">{title}</Label>
          : <div className="font-medium">{title}</div>}
        {description && <div className="text-xs leading-5 text-muted-foreground">{description}</div>}
      </div>
      <div className="ml-auto min-w-0 max-w-full">{control}</div>
    </div>
  )
}
