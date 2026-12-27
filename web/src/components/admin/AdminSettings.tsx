import { useState } from "react"
import { ArrowLeft, ChartNoAxesColumn, Cpu, PanelsTopLeft, ShieldCheck, Users } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { cn } from "@/lib/utils"
import { PolicySwitches } from "./PolicySwitches"
import { ProviderHub } from "./ProviderHub"
import { SystemSettings } from "./SystemSettings"
import { UsageOverview } from "./UsageOverview"
import { UserQuotas } from "./UserQuotas"

export default function AdminSettings({ close, reload }: { close: () => void; reload: () => Promise<void> }) {
  const [category, setCategory] = useState("Providers")
  const sections = [
    { group: "Workspace", label: "Access", icon: ShieldCheck, panel: <PolicySwitches reload={reload} />,
      description: "Choose what everyone in this workspace can see and do." },
    { group: "Workspace", label: "Users & Quotas", icon: Users, panel: <UserQuotas />,
      description: "Set spending and request limits for each person." },
    { group: "Agents", label: "Providers", icon: PanelsTopLeft, panel: <ProviderHub />,
      description: "Yumi uses healthy subscriptions first, then falls back to API keys." },
    { group: "System", label: "System & Network", icon: Cpu, panel: <SystemSettings />,
      description: "Manage cloud computer resources and connections to providers." },
    { group: "System", label: "Usage", icon: ChartNoAxesColumn, panel: <UsageOverview />,
      description: "Review workspace spending, token counts and recent requests." },
  ]
  const active = sections.find(section => section.label === category)!

  return (
    <div className="flex h-dvh flex-col overflow-hidden md:flex-row">
      <nav aria-label="Settings" className="flex shrink-0 items-center gap-3 border-b bg-sidebar/60 p-3 md:block md:w-48 md:overflow-y-auto md:border-r md:border-b-0 md:px-2">
        <Button autoFocus variant="ghost" size="sm" className="justify-start text-muted-foreground md:w-full" onClick={close}>
          <ArrowLeft /> <span>Back<span className="hidden md:inline"> to chat</span></span>
        </Button>
        <div className="mt-6 hidden space-y-5 md:block">
          {[...new Set(sections.map(section => section.group))].map(group => (
            <div key={group} className="space-y-0.5" role="group" aria-label={group}>
              <p className="px-2.5 pb-1 text-xs font-medium text-muted-foreground">{group}</p>
              {sections.filter(section => section.group === group).map(({ label, icon: Icon }) => (
                <Button key={label} variant="ghost" size="sm"
                  className={cn("w-full justify-start gap-2.5 rounded-lg px-2.5 py-1.5 text-[13px]",
                    label === category
                      ? "bg-primary/10 font-medium text-foreground hover:bg-primary/10 dark:hover:bg-primary/10"
                      : "font-normal text-muted-foreground hover:bg-foreground/[0.04] dark:hover:bg-foreground/[0.04]")}
                  aria-current={label === category ? "page" : undefined} onClick={() => setCategory(label)}>
                  <Icon /> {label}
                </Button>
              ))}
            </div>
          ))}
        </div>
        <Select value={category} onValueChange={setCategory}>
          <SelectTrigger size="sm" aria-label="Settings category" className="ml-auto min-w-0 bg-card md:hidden">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {sections.map(({ label, icon: Icon }) => (
              <SelectItem key={label} value={label}><Icon />{label}</SelectItem>
            ))}
          </SelectContent>
        </Select>
      </nav>
      <main key={category} className="min-h-0 min-w-0 flex-1 overflow-y-auto bg-background px-4 py-7 sm:px-6">
        <div className={cn("mx-auto space-y-6", category === "Providers" ? "max-w-4xl" : "max-w-[640px]")}>
          <header className="space-y-1">
            <h1 className="text-lg font-semibold tracking-tight">{category}</h1>
            <p className="text-[13px] text-muted-foreground">{active.description}</p>
          </header>
          {active.panel}
        </div>
      </main>
    </div>
  )
}
