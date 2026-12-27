import type { ComponentProps } from "react"
import { Input } from "@/components/ui/input"
import { cn } from "@/lib/utils"

type Props = ComponentProps<typeof Input> & { unit?: string; currency?: boolean }

export function UnitInput({ unit, currency, ...props }: Props) {
  return (
    <div className={cn("flex h-9 max-w-full items-center gap-2 rounded-lg border border-input bg-background px-2.5 sm:h-8 dark:bg-input/32",
      "text-xs whitespace-nowrap text-muted-foreground shadow-xs/5 focus-within:border-ring focus-within:ring-2 focus-within:ring-ring/40",
      unit ? "w-48" : "w-full")}>
      {currency && <span>$</span>}
      <Input required {...props} type="number" aria-description={[currency && "USD", unit].filter(Boolean).join(" ")}
        className="h-full min-w-0 flex-1 [appearance:textfield] rounded-none border-0 bg-transparent p-0 text-right text-foreground tabular-nums shadow-none focus-visible:ring-0 sm:h-full dark:bg-transparent [&::-webkit-inner-spin-button]:appearance-none" />
      {unit && <span className="min-w-14">{unit}</span>}
    </div>
  )
}
