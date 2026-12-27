import type { ReactNode } from "react"
import { Card } from "@/components/ui/card"
import { Label } from "@/components/ui/label"

interface Setting {
  title: ReactNode
  description?: ReactNode
}

export function SettingSection({ title, description, children }: Setting & { children: ReactNode }) {
  return (
    <section className="min-w-0">
      <header className="mb-2 space-y-1">
        <h2 className="text-[13px] font-semibold">{title}</h2>
        {description && <p className="text-xs text-muted-foreground">{description}</p>}
      </header>
      <Card className="gap-0 divide-y divide-border/50 overflow-hidden rounded-[10px] border border-border/60 bg-card/50 py-0 shadow-xs/5">{children}</Card>
    </section>
  )
}

interface RowProps extends Setting {
  htmlFor?: string
  control: ReactNode
}

export function SettingRow({ title, description, htmlFor, control }: RowProps) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 px-4 py-3 text-[13px]">
      <div className="min-w-0 flex-[1_1_10rem] space-y-0.5 wrap-anywhere">
        {htmlFor ? <Label htmlFor={htmlFor} className="leading-5">{title}</Label>
          : <div className="font-medium">{title}</div>}
        {description && <div className="text-xs leading-[18px] text-muted-foreground">{description}</div>}
      </div>
      <div className="ml-auto min-w-0 max-w-full">{control}</div>
    </div>
  )
}
