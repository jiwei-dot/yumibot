import { useState } from "react"
import { ArrowLeft, ChartNoAxesColumn, Cpu, PanelsTopLeft, ShieldCheck, Users } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { PolicySwitches } from "./PolicySwitches"
import { ProviderHub } from "./ProviderHub"
import { SystemSettings } from "./SystemSettings"
import { UsageOverview } from "./UsageOverview"
import { UserQuotas } from "./UserQuotas"

export default function AdminSettings({ close, reload }: { close: () => void; reload: () => Promise<void> }) {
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
    <div className="flex h-dvh flex-col overflow-hidden md:flex-row">
      <nav aria-label="Settings" className="flex shrink-0 items-center gap-3 border-b bg-sidebar/60 p-3 md:block md:w-56 md:overflow-y-auto md:border-r md:border-b-0">
        <Button autoFocus variant="ghost" className="h-8 justify-start text-[13px] md:w-full" onClick={close}>
          <ArrowLeft /> <span>Back<span className="hidden md:inline"> to chat</span></span>
        </Button>
        <div className="mt-6 hidden space-y-0.5 md:block">
          <p className="px-3 pb-2 text-xs font-medium tracking-wider text-muted-foreground uppercase">Settings</p>
          {sections.map(({ label, icon: Icon }) => (
            <Button key={label} variant="ghost"
              className="h-8 w-full justify-start gap-2.5 text-[13px] text-muted-foreground aria-[current=page]:bg-accent aria-[current=page]:text-foreground"
              aria-current={label === category ? "page" : undefined} onClick={() => setCategory(label)}>
              <Icon /> {label}
            </Button>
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
      <main key={category} className="min-h-0 min-w-0 flex-1 overflow-y-auto bg-background">
        <div className="mx-auto max-w-2xl space-y-6 px-6 py-7 max-sm:px-4">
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
