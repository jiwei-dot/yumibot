import { LogOut, Orbit, Settings2, SquarePen, Trash2 } from "lucide-react"
import type { Thread, User } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Confirm } from "@/components/ui/confirm"
import { Separator } from "@/components/ui/separator"
import { cn } from "@/lib/utils"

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
    <aside className="flex h-full flex-col gap-4 bg-muted px-3 py-4">
      <div className="flex h-8 items-center gap-2 px-2 font-semibold tracking-tight">
        <Orbit className="size-6 text-brand" /> YumiBot
      </div>
      <Button variant="outline" className="justify-start rounded-xl" onClick={() => select()}><SquarePen /> New chat</Button>
      <nav aria-label="Chats" className="flex-1 space-y-1 overflow-y-auto">
        <p className="px-2 py-2 text-xs font-medium text-muted-foreground">Recent</p>
        {!threads.length && <p className="px-2 text-sm text-muted-foreground">No chats yet</p>}
        {threads.map(thread => (
          <div key={thread.id} className={cn("group flex items-center rounded-lg pr-1 hover:bg-accent",
            thread.id === current && "bg-accent")}>
            <button aria-current={current === thread.id} className="min-w-0 flex-1 truncate rounded-lg p-2 text-left text-sm"
              onClick={() => select(thread.id)}>{thread.title || "New chat"}</button>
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
      {user.role === "admin" && (
        <Button variant="outline" className="justify-start rounded-xl" aria-haspopup="dialog" onClick={openSettings}>
          <Settings2 /> Settings
        </Button>
      )}
      <Separator />
      <div className="flex items-center gap-1">
        <span className="grid size-8 place-items-center rounded-full border bg-background text-sm font-medium uppercase">
          {user.username.slice(0, 1)}
        </span>
        <span className="ml-1 flex-1 truncate text-sm font-medium">{user.username}</span>
        <Button size="icon-sm" variant="ghost" title="Sign out" aria-label="Sign out" onClick={logout}><LogOut /></Button>
      </div>
    </aside>
  )
}
