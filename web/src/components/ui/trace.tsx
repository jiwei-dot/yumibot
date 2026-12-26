import type { ComponentProps } from "react"
import { Ban, Check, ChevronRight, CircleAlert, LoaderCircle } from "lucide-react"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "./collapsible"
import { cn } from "@/lib/utils"

export function Trace({ className, ...props }: ComponentProps<typeof Collapsible>) {
  return <Collapsible data-slot="trace" className={cn("text-sm text-muted-foreground", className)} {...props} />
}

export function TraceTrigger({ children, className, ...props }: ComponentProps<typeof CollapsibleTrigger>) {
  return (
    <CollapsibleTrigger data-slot="trace-trigger" className={cn(
      "group flex max-w-full items-center gap-2 rounded hover:text-foreground", className
    )} {...props}>
      {children}
      <ChevronRight className="size-3.5 shrink-0 transition-transform group-data-[state=open]:rotate-90" />
    </CollapsibleTrigger>
  )
}

export function TraceContent({ className, ...props }: ComponentProps<typeof CollapsibleContent>) {
  return <CollapsibleContent data-slot="trace-content" className={cn("pt-3", className)} {...props} />
}

const icons = { pending: LoaderCircle, running: LoaderCircle, succeeded: Check, failed: CircleAlert, canceled: Ban }
type State = keyof typeof icons

export function TraceIcon({ status }: { status: State }) {
  const Icon = icons[status]
  return <Icon aria-label={status} className={cn("size-4 shrink-0",
    Icon === LoaderCircle && "motion-safe:animate-spin", status === "failed" && "text-destructive")} />
}

export function TraceStep({ status, className, children, ...props }: ComponentProps<"li"> & { status: State }) {
  return (
    <li data-slot="trace-step" className={cn(
      "relative flex gap-3 pb-3 before:absolute before:inset-y-0 before:left-2 before:border-l last:pb-0 last:before:hidden",
      className
    )} {...props}>
      <span className="relative h-fit bg-background py-0.5"><TraceIcon status={status} /></span>
      <span className="min-w-0 whitespace-pre-wrap [overflow-wrap:anywhere]">{children}</span>
    </li>
  )
}
