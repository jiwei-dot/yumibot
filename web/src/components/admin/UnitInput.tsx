import type { ComponentProps } from "react"
import { Input } from "@/components/ui/input"
import { cn } from "@/lib/utils"

type Props = ComponentProps<typeof Input> & { unit?: string; currency?: boolean }

export function UnitInput({ unit, currency, ...props }: Props) {
  return (
    <div className={cn("flex h-8 max-w-full items-center gap-2 rounded-md border bg-background px-2.5",
      "text-xs whitespace-nowrap text-muted-foreground inset-shadow-[0_1px_2px_#00000008] focus-within:ring-2 focus-within:ring-ring/40",
      unit ? "w-48" : "w-full")}>
      {currency && <span>$</span>}
      <Input {...props} type="number" required aria-description={[currency && "USD", unit].filter(Boolean).join(" ")}
        className="h-full min-w-0 flex-1 [appearance:textfield] rounded-none border-0 bg-transparent p-0 text-right font-mono text-foreground tabular-nums shadow-none focus-visible:ring-0 [&::-webkit-inner-spin-button]:appearance-none" />
      {unit && <span className="min-w-14">{unit}</span>}
    </div>
  )
}
