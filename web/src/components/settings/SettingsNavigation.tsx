import { useState, type RefObject } from "react"
import { Search, X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { cn } from "@/lib/utils"
import { matches, type visibleTabs, type Destination, type Tab } from "./settingsRegistry"

interface Props {
  tabs: ReturnType<typeof visibleTabs>
  active: Tab
  navigate: (destination: Destination) => void
  query: string
  setQuery: (query: string) => void
  search: RefObject<HTMLInputElement | null>
}

export function SettingsNavigation({ tabs, active, navigate, query, setQuery, search }: Props) {
  const [focused, setFocused] = useState(false)
  const results = query.trim() && matches(query, tabs)
  const expanded = focused || results
  return (
    <div className="w-14 shrink-0 md:w-60">
      <nav data-slot="settings-sidebar" aria-label="Settings"
        onBlur={e => {
          if (!e.currentTarget.contains(e.relatedTarget)) setFocused(false)
        }} className={cn(
        "flex h-full flex-col gap-5 overflow-y-auto border-r border-border/60 bg-sidebar px-2 py-4 md:px-3",
        expanded && "max-md:absolute max-md:inset-y-0 max-md:left-0 max-md:z-10 max-md:w-60 max-md:shadow-xl"
      )}>
        <div className="relative">
          <Search className="pointer-events-none absolute top-2 left-3 size-4 text-muted-foreground" />
          <Input ref={search} aria-label="Search settings" aria-keyshortcuts="/" placeholder="Search settings"
            value={query} onChange={e => setQuery(e.target.value)} onFocus={() => setFocused(true)}
            onKeyDown={e => {
              if (e.key === "Enter" && !e.nativeEvent.isComposing && results && results[0]) navigate(results[0])
            }} className={cn("h-8 ps-9 pe-6 text-sm", !expanded && "max-md:px-0 max-md:placeholder:opacity-0")} />
          {query && <Button size="icon-xs" variant="ghost" className="absolute top-1 right-1 text-muted-foreground"
            aria-label="Clear search" onClick={() => { setQuery(""); search.current?.focus() }}><X /></Button>}
          {!expanded && <kbd aria-hidden className="absolute top-1.5 right-3 hidden text-xs text-muted-foreground md:block">/</kbd>}
        </div>
        {results ? <div aria-label="Search results" role="group">
          {!results.length && <p role="status" className="px-2 text-xs text-muted-foreground">No settings found</p>}
          {results.map(({ title, tab, target }) => (
            <Button key={target ?? tab} variant="ghost" className="h-auto w-full flex-col items-start gap-0.5 px-2 py-2 text-left whitespace-normal sm:h-auto"
              onClick={() => navigate({ tab, target })}>
              {title}{target && <span className="text-xs font-normal text-muted-foreground">{tab}</span>}
            </Button>
          ))}
        </div> : [...new Set(tabs.map(tab => tab.group))].map(group => (
          <div key={group} role="group" aria-label={group || "Preferences"} className="space-y-0.5">
            {group && <p className="hidden px-2.5 pb-1 text-xs font-medium text-muted-foreground/80 md:block">{group}</p>}
            {tabs.filter(tab => tab.group === group).map(({ label, icon: Icon }) => (
              <Button key={label} variant="ghost" title={label} aria-label={label}
                aria-current={label === active ? "page" : undefined} onClick={() => navigate({ tab: label })}
                className={cn("h-9 w-full gap-2.5 px-2 text-sm has-[>svg]:px-2.5 sm:h-9 md:justify-start",
                  label === active ? "bg-sidebar-row-selected text-foreground hover:bg-sidebar-row-selected dark:hover:bg-sidebar-row-selected"
                    : "text-muted-foreground hover:text-foreground")}>
                <Icon /><span className={expanded ? "" : "max-md:sr-only"}>{label}</span>
              </Button>
            ))}
          </div>
        ))}
      </nav>
    </div>
  )
}
