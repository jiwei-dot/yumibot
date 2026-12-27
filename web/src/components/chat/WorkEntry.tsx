import type { ReactNode } from "react"
import { Bot, Brain, ChevronRight, CircleAlert, FileText, MessageSquare, Search, SquarePen, Terminal, Wrench } from "lucide-react"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import type { WorkItem } from "./deriveTurnView"

export const traceButton = "group/step flex min-h-6 w-full items-center gap-2 rounded text-left hover:text-foreground"

export function delegationTool(item: WorkItem) {
  return /^(?:mcp__yumibot__)?(delegate_task|wait_task|task_status|cancel_task)$/.exec(item.name || item.text)?.[1]
}

export function describe(item: WorkItem) {
  const { kind, text, name, target, phase } = item
  const subject = target || text
  switch (kind) {
    case "reasoning": return { Icon: Brain, label: text }
    case "command": return { Icon: Terminal, label: `${phase === "running" ? "Running" : "Ran"} ${subject}` }
    case "file": {
      const edit = /edit|writ|patch|creat|updat|modif|delet/i.test(name || text)
      const action = name || (edit ? "Edit" : "Read")
      return { Icon: edit ? SquarePen : FileText, label: action === subject ? subject : `${action} ${subject}` }
    }
    case "tool": {
      const Icon = /search|grep|glob/i.test(name || text) ? Search : Wrench
      return { Icon, label: name && name !== subject ? `${name} ${subject}` : subject }
    }
    case "delegation": return { Icon: Bot, label: delegationTool(item) ? "Subagent" : item.name || text }
    case "commentary": return { Icon: MessageSquare, label: text }
  }
}

export function Activity({ item }: { item: WorkItem }) {
  return <p className="truncate">{describe(item).label}</p>
}

export function TraceStep({ row, children }: { row: ReactNode; children?: ReactNode }) {
  if (!children) return <li data-slot="trace-step" className="flex min-h-6 items-center gap-2">{row}</li>
  return (
    <li data-slot="trace-step">
      <Collapsible>
        <CollapsibleTrigger className={traceButton}>
          {row}
          <ChevronRight className="size-3.5 shrink-0 transition-transform group-data-[state=open]/step:rotate-90" />
        </CollapsibleTrigger>
        {children}
      </Collapsible>
    </li>
  )
}

export function WorkEntry({ item }: { item: WorkItem }) {
  const { Icon, label } = describe(item)
  const command = item.kind === "command"
  const prose = item.kind === "reasoning" || item.kind === "commentary"
  const expandable = command || (prose && (label.length > 80 || label.includes("\n")))
  const preview = label.replace(/\s+/g, " ")
  const row = <>
    {item.phase === "failed" ? <CircleAlert aria-label="Failed" className="size-3.5 shrink-0 text-destructive" /> :
      <Icon aria-label={item.phase} className="size-3.5 shrink-0" />}
    <span className="min-w-0 flex-1 truncate" title={expandable ? undefined : label}>{preview}</span>
  </>
  return (
    <TraceStep row={row}>
      {expandable && <CollapsibleContent className="py-1 pl-5.5">
        {command ? <pre className="rounded-md bg-muted p-2 font-mono text-xs whitespace-pre-wrap wrap-anywhere">
          {item.target || item.text}
        </pre> : <p className="whitespace-pre-wrap wrap-anywhere">{item.text}</p>}
      </CollapsibleContent>}
    </TraceStep>
  )
}
