import { LogOut, Orbit, Settings2, SquarePen, Trash2 } from "lucide-react"
import type { Thread, User } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Confirm } from "@/components/ui/confirm"
import { cn } from "@/lib/utils"
import { ThemeButton } from "./Theme"

interface Props {
  user: User
  threads: Thread[]
  current?: string
  select: (id?: string) => void
  remove: (id: string) => Promise<void>
  openSettings: () => void
  logout: () => void
}

export function Sidebar({ user, threads, current, select, remove, openSettings, logout }: Props) {
  return (
    <aside className="flex h-full flex-col gap-3 bg-sidebar p-2.5">
      <div className="flex h-8 items-center gap-2 px-2 font-semibold tracking-tight">
        <Orbit className="size-5 text-brand" /> YumiBot
      </div>
      <Button variant="ghost" className="h-8 justify-start text-[13px] has-[>svg]:px-2" onClick={() => select()}>
        <SquarePen /> New chat
      </Button>
      <nav aria-label="Chats" className="flex-1 space-y-0.5 overflow-y-auto">
        <p className="px-2 py-1.5 text-xs font-medium text-muted-foreground">Recent</p>
        {!threads.length && <p className="px-2 text-xs text-muted-foreground">No chats yet</p>}
        {threads.map(thread => (
          <div key={thread.id} className={cn("group flex items-center rounded-md pr-1 hover:bg-accent",
            thread.id === current && "bg-accent")}>
            <Button variant="ghost" aria-current={current === thread.id}
              className="h-8 min-w-0 flex-1 justify-start px-2 text-[13px] font-normal" onClick={() => select(thread.id)}>
              <span className="truncate">{thread.title || "New chat"}</span>
            </Button>
            <Confirm title="Delete this chat?" description="The conversation will be permanently removed."
              action="Delete" onConfirm={() => remove(thread.id)}>
              <Button size="icon-xs" variant="ghost" aria-label={`Delete ${thread.title || "chat"}`}
                className="text-muted-foreground hover:text-destructive lg:opacity-0 lg:group-focus-within:opacity-100 lg:group-hover:opacity-100">
                <Trash2 />
              </Button>
            </Confirm>
          </div>
        ))}
      </nav>
      <footer className="space-y-1 border-t pt-2 text-muted-foreground">
        {user.role === "admin" && (
          <Button variant="ghost" aria-keyshortcuts="Meta+, Control+," onClick={openSettings}
            className="h-8 w-full justify-start text-[13px] text-muted-foreground hover:bg-accent hover:text-foreground has-[>svg]:px-2">
            <Settings2 /> Settings
            <kbd aria-hidden className="ml-auto font-mono text-[11px] opacity-60">⌘,</kbd>
          </Button>
        )}
        <div className="flex items-center pl-1">
          <span className="grid size-6 place-items-center rounded-md bg-accent text-xs font-medium text-foreground uppercase">
            {user.username.slice(0, 1)}
          </span>
          <span className="ml-2 flex-1 truncate font-medium text-foreground">{user.username}</span>
          <ThemeButton />
          <Button size="icon-sm" variant="ghost" title="Sign out" aria-label="Sign out" onClick={logout}>
            <LogOut className="size-3.5" />
          </Button>
        </div>
      </footer>
    </aside>
  )
}
