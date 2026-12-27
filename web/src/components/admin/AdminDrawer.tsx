import { useState } from "react"
import { ChartNoAxesColumn, Cpu, PanelsTopLeft, Settings2, ShieldCheck, Users } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { PolicySwitches } from "./PolicySwitches"
import { ProviderHub } from "./ProviderHub"
import { SystemSettings } from "./SystemSettings"
import { UsageOverview } from "./UsageOverview"
import { UserQuotas } from "./UserQuotas"

export default function AdminDrawer({ close, reload }: { close: () => void; reload: () => Promise<void> }) {
  const [category, setCategory] = useState("Providers")
  const sections = [
    { label: "Providers", icon: PanelsTopLeft, panel: <ProviderHub />,
      description: "Yumi uses healthy subscriptions first, then falls back to API keys." },
    { label: "Access", icon: ShieldCheck, panel: <PolicySwitches reload={reload} />,
      description: "Choose what everyone in this workspace can see and do." },
    { label: "Users & Quotas", icon: Users, panel: <UserQuotas />,
      description: "Set spending and request limits for each person." },
    { label: "System & Network", icon: Cpu, panel: <SystemSettings />,
      description: "Manage cloud computer resources and connections to providers." },
    { label: "Usage", icon: ChartNoAxesColumn, panel: <UsageOverview />,
      description: "Review workspace spending, token counts and recent requests." },
  ]
  const active = sections.find(section => section.label === category)!

  return (
    <Dialog open onOpenChange={open => { if (!open) close() }}>
      <DialogContent className="flex h-[84vh] w-[94vw] max-w-none flex-col gap-0 overflow-hidden p-0 sm:max-w-5xl md:flex-row">
        <nav aria-label="Settings" className="shrink-0 border-b bg-muted/40 p-3 md:w-56 md:overflow-y-auto md:border-r md:border-b-0">
          <DialogTitle className="flex items-center gap-2 px-3 pt-1 pb-4 text-base tracking-tight md:pt-5 md:pb-7">
            <Settings2 className="size-4" /> Settings
          </DialogTitle>
          <div className="hidden space-y-1 md:block">
            {sections.map(({ label, icon: Icon }) => (
              <Button key={label} variant={label === category ? "outline" : "ghost"}
                className="w-full justify-start gap-3 px-3 text-muted-foreground aria-[current=page]:text-foreground"
                aria-current={label === category ? "page" : undefined} onClick={() => setCategory(label)}>
                <Icon /> {label}
              </Button>
            ))}
          </div>
          <Select value={category} onValueChange={setCategory}>
            <SelectTrigger aria-label="Settings category" className="w-full bg-background md:hidden"><SelectValue /></SelectTrigger>
            <SelectContent>
              {sections.map(({ label, icon: Icon }) => (
                <SelectItem key={label} value={label}><Icon />{label}</SelectItem>
              ))}
            </SelectContent>
          </Select>
        </nav>
        <div key={category} className="min-h-0 min-w-0 flex-1 overflow-y-auto p-6 text-sm sm:p-8">
          <div className="mx-auto max-w-2xl space-y-7">
            <header className="space-y-1.5 md:pr-5">
              <h2 className="text-2xl font-semibold tracking-tight">{category}</h2>
              <DialogDescription>{active.description}</DialogDescription>
            </header>
            {active.panel}
          </div>
        </div>
      </DialogContent>
    </Dialog>
  )
}
