import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { PolicySwitches } from "./PolicySwitches"
import { AccountPools } from "./AccountPools"
import { UsageOverview } from "./UsageOverview"

export default function AdminDrawer({ close, reload }: { close: () => void; reload: () => Promise<void> }) {
  return (
    <Sheet open onOpenChange={open => { if (!open) close() }}>
      <SheetContent className="w-full gap-6 p-5 sm:max-w-xl sm:p-7">
        <SheetHeader className="p-0">
          <SheetTitle>Admin settings</SheetTitle>
          <SheetDescription>Manage access, accounts, and usage for everyone.</SheetDescription>
        </SheetHeader>
        <Tabs defaultValue="policy" className="min-h-0 gap-6">
          <TabsList className="w-full">
            <TabsTrigger value="policy">Access</TabsTrigger>
            <TabsTrigger value="accounts">Accounts</TabsTrigger>
            <TabsTrigger value="usage">Usage</TabsTrigger>
          </TabsList>
          <TabsContent value="policy" className="overflow-y-auto p-1"><PolicySwitches reload={reload} /></TabsContent>
          <TabsContent value="accounts" className="overflow-y-auto p-1"><AccountPools /></TabsContent>
          <TabsContent value="usage" className="overflow-y-auto p-1"><UsageOverview /></TabsContent>
        </Tabs>
      </SheetContent>
    </Sheet>
  )
}
