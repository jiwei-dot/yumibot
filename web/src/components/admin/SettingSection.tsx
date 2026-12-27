import type { ReactNode } from "react"
import { Card } from "@/components/ui/card"
import { Label } from "@/components/ui/label"

interface Setting {
  title: ReactNode
  description?: ReactNode
}

export function SettingSection({ title, description, children }: Setting & { children: ReactNode }) {
  return (
    <section className="min-w-0 space-y-2">
      <header className="space-y-1">
        <h2 className="text-[13px] font-medium">{title}</h2>
        {description && <p className="text-xs text-muted-foreground">{description}</p>}
      </header>
      <Card className="gap-0 divide-y overflow-hidden rounded-lg border bg-card py-0 shadow-xs dark:inset-shadow-[0_1px_0_#ffffff08]">{children}</Card>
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
