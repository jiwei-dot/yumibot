import { useRef, useState, type ReactNode } from "react"
import { Dialog, DialogContent } from "@/components/ui/dialog"
import { SettingsBreadcrumb } from "./SettingsBreadcrumb"
import { SearchDestination, SettingsPage } from "./SettingsLayout"
import { SettingsNavigation } from "./SettingsNavigation"
import { visibleTabs, type Destination, type Tab } from "./settingsRegistry"

interface Props {
  isAdmin: boolean
  close: () => void
  children: (tab: Tab) => ReactNode
  initialSection?: Tab
}

export function SettingsShell({ isAdmin, close, children, initialSection = "General" }: Props) {
  const [destination, setDestination] = useState<Destination>({ tab: initialSection })
  const tabs = visibleTabs(isAdmin)
  const active = tabs.some(tab => tab.label === destination.tab) ? destination.tab : "General"
  const [query, setQuery] = useState("")
  const search = useRef<HTMLInputElement>(null)
  const pane = useRef<HTMLDivElement>(null)

  function navigate(next: Destination) {
    setQuery("")
    setDestination(next)
    if (pane.current) {
      pane.current.focus()
      if (!next.target) pane.current.scrollTop = 0
    }
  }

  return (
    <Dialog open onOpenChange={open => { if (!open) close() }}>
      <DialogContent data-slot="settings-shell" showCloseButton={false} aria-describedby={undefined}
        overlayClassName="bg-background/60 dark:bg-background/64 backdrop-blur-xs"
        className="flex h-dvh max-w-none gap-0 overflow-hidden rounded-none border border-border/60 p-0 text-sm shadow-2xl sm:max-h-[min(60rem,calc(100dvh-3rem))] sm:w-[calc(100%-3rem)] sm:max-w-[80rem] sm:rounded-2xl"
        onOpenAutoFocus={e => { e.preventDefault(); pane.current?.focus() }}
        onCloseAutoFocus={e => e.preventDefault()}
        onEscapeKeyDown={e => {
          if (e.target instanceof HTMLElement && e.target.closest("[data-escape-cancel]")) {
            e.preventDefault()
            return
          }
          if (e.isComposing || query) {
            e.preventDefault()
            if (e.isComposing) return
            setQuery("")
            pane.current?.focus()
          }
        }}
        onKeyDown={e => {
          if (e.key !== "/" || e.nativeEvent.isComposing || e.ctrlKey || e.metaKey || e.altKey || e.defaultPrevented) return
          if (!(e.target instanceof HTMLElement) || !e.currentTarget.contains(e.target)
            || e.target.closest("input, textarea, [contenteditable=true]")) return
          e.preventDefault()
          search.current?.focus()
        }}>
        <SettingsNavigation tabs={tabs} active={active} navigate={navigate} query={query} setQuery={setQuery} search={search} />
        <div className="flex min-w-0 flex-1 flex-col">
          <SettingsBreadcrumb active={active} />
          <div tabIndex={-1} ref={pane} className="min-h-0 flex-1 overflow-y-auto outline-none [scrollbar-gutter:stable]">
            <SearchDestination value={destination}>
              <SettingsPage>{children(active)}</SettingsPage>
            </SearchDestination>
          </div>
        </div>
      </DialogContent>
    </Dialog>
  )
}
