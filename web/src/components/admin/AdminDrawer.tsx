import { ChartNoAxesColumn, Cpu, PanelsTopLeft, Settings2, ShieldCheck, Users } from "lucide-react"
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { PolicySwitches } from "./PolicySwitches"
import { ProviderHub } from "./ProviderHub"
import { SystemSettings } from "./SystemSettings"
import { UsageOverview } from "./UsageOverview"
import { UserQuotas } from "./UserQuotas"

export default function AdminDrawer({ close, reload }: { close: () => void; reload: () => Promise<void> }) {
  const tabs = [
    { label: "Providers", icon: PanelsTopLeft, panel: <ProviderHub /> },
    { label: "Access", icon: ShieldCheck, panel: <PolicySwitches reload={reload} /> },
    { label: "Users & Quotas", icon: Users, panel: <UserQuotas /> },
    { label: "System & Network", icon: Cpu, panel: <SystemSettings /> },
    { label: "Usage", icon: ChartNoAxesColumn, panel: <UsageOverview /> },
  ]

  return (
    <Sheet open onOpenChange={open => { if (!open) close() }}>
      <SheetContent className="w-full gap-0 sm:max-w-3xl">
        <SheetHeader className="flex-row items-center gap-3 p-5 sm:p-7">
          <span className="grid size-10 place-items-center rounded-xl border bg-muted"><Settings2 className="size-5" /></span>
          <div>
            <SheetTitle className="text-xl tracking-tight">Settings</SheetTitle>
            <SheetDescription>Manage this workspace for everyone.</SheetDescription>
          </div>
        </SheetHeader>
        <Tabs defaultValue="Providers" className="min-h-0 flex-1 gap-0">
          <div className="shrink-0 border-b px-4 pb-4 sm:px-7">
            <TabsList aria-label="Settings" className="w-full flex-wrap gap-1 group-data-[orientation=horizontal]/tabs:h-auto">
              {tabs.map(({ label, icon: Icon }) => (
                <TabsTrigger key={label} value={label} className="h-8 text-xs sm:text-sm">
                  <Icon className="hidden md:block" />{label}
                </TabsTrigger>
              ))}
            </TabsList>
          </div>
          {tabs.map(({ label, panel }) => (
            <TabsContent key={label} value={label} className="overflow-y-auto p-4 text-sm sm:p-7">
              {panel}
            </TabsContent>
          ))}
        </Tabs>
      </SheetContent>
    </Sheet>
  )
}
