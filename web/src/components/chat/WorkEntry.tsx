import { Bot, Brain, ChevronRight, CircleAlert, FileText, MessageSquare, Search, SquarePen, Terminal, Wrench } from "lucide-react"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import type { WorkItem } from "./deriveTurnView"
import { SubagentRow } from "./SubagentRow"

function describe({ kind, text, name, target, phase }: WorkItem) {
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
    case "delegation": return { Icon: Bot, label: name || text }
    case "commentary": return { Icon: MessageSquare, label: text }
  }
}

export function Activity({ item }: { item: WorkItem }) {
  return <p className="truncate">{describe(item).label}</p>
}

export function WorkEntry({ item }: { item: WorkItem }) {
  if (item.kind === "delegation") return <SubagentRow item={item} />
  const { Icon, label } = describe(item)
  const command = item.kind === "command"
  const expandable = command || (item.kind === "reasoning" && (label.length > 100 || label.includes("\n")))
  const preview = label.replace(/\s+/g, " ")
  const row = <>
    {item.phase === "failed" ? <CircleAlert aria-label="Failed" className="size-3.5 shrink-0 text-destructive" /> :
      <Icon aria-label={item.phase} className="size-3.5 shrink-0" />}
    <span className="truncate" title={expandable ? undefined : label}>
      {expandable && preview.length > 100 ? preview.slice(0, 99) + "…" : preview}
    </span>
  </>
  if (!expandable) return <li data-slot="trace-step" className="flex min-h-6 items-center gap-2">{row}</li>
  return (
    <li data-slot="trace-step">
      <Collapsible>
        <CollapsibleTrigger className="group/step flex min-h-6 max-w-full items-center gap-2 rounded text-left hover:text-foreground">
          {row}
          <ChevronRight className="size-3.5 shrink-0 group-data-[state=open]/step:rotate-90" />
        </CollapsibleTrigger>
        <CollapsibleContent className="py-1 pl-5">
          {command ? <pre className="rounded-md bg-muted p-2 font-mono text-xs whitespace-pre-wrap wrap-anywhere">
            {item.target || item.text}
          </pre> : <p className="whitespace-pre-wrap wrap-anywhere">{item.text}</p>}
        </CollapsibleContent>
      </Collapsible>
    </li>
  )
}
