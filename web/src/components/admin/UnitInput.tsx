import type { ComponentProps } from "react"
import { Input } from "@/components/ui/input"

export function UnitInput({ unit, currency, ...props }: ComponentProps<typeof Input> & { unit: string; currency?: boolean }) {
  return (
    <div className="flex items-center gap-1.5 text-xs whitespace-nowrap text-muted-foreground">
      {currency && "$"}
      <Input type="number" required className="w-24 text-right text-foreground tabular-nums" {...props} />
      <span className="min-w-14">{unit}</span>
    </div>
  )
}
