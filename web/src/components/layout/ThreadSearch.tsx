import { useEffect, useId, useRef, useState } from "react"
import { MessageSquare, Search } from "lucide-react"
import type { Thread } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"

interface Props {
  threads: Thread[]
  select: (id: string) => void
  close: () => void
}

export function ThreadSearch({ threads, select, close }: Props) {
  const [query, setQuery] = useState("")
  const [index, setIndex] = useState(0)
  const previous = useRef(document.activeElement)
  const list = useId()
  const term = query.trim().toLowerCase()
  const matches = threads.filter(t => (t.title || "New chat").toLowerCase().includes(term))
  const current = Math.max(0, Math.min(index, matches.length - 1))
  const activeId = matches.length ? `${list}-${current}` : undefined

  useEffect(() => {
    if (activeId) document.getElementById(activeId)?.scrollIntoView({ block: "nearest" })
  }, [activeId, query])

  function choose(thread: Thread) {
    close()
    select(thread.id)
  }

  return (
    <Dialog open onOpenChange={open => { if (!open) close() }}>
      <DialogContent aria-describedby={undefined} className="gap-2 p-3" showCloseButton={false}
        onCloseAutoFocus={e => {
          e.preventDefault()
          if (previous.current instanceof HTMLElement && previous.current.isConnected) previous.current.focus()
        }}>
        <DialogTitle className="sr-only">Switch chat</DialogTitle>
        <div className="flex items-center gap-2 border-b px-2 pb-2">
          <Search className="size-4 text-muted-foreground" />
          <Input role="combobox" aria-label="Filter chats" aria-expanded aria-controls={list} aria-activedescendant={activeId}
            placeholder="Search chats…" className="border-0 bg-transparent px-0 shadow-none focus-visible:ring-0"
            value={query} onChange={e => { setQuery(e.target.value); setIndex(0) }}
            onKeyDown={e => {
              if (e.nativeEvent.isComposing || !matches.length) return
              if (e.key === "Enter") choose(matches[current])
              else if (e.key === "ArrowDown") setIndex((current + 1) % matches.length)
              else if (e.key === "ArrowUp") setIndex((current + matches.length - 1) % matches.length)
              else return
              e.preventDefault()
            }} />
          <Button variant="ghost" size="xs" className="text-muted-foreground" onClick={close}>Esc</Button>
        </div>
        <div id={list} role="listbox" aria-label="Matching chats" className="max-h-[50dvh] overflow-y-auto">
          {matches.map((thread, i) => (
            <Button key={thread.id} role="option" id={`${list}-${i}`} aria-selected={current === i} tabIndex={-1}
              variant={current === i ? "secondary" : "ghost"} className="w-full justify-start font-normal"
              onClick={() => choose(thread)}>
              <MessageSquare className="text-muted-foreground" /><span className="truncate">{thread.title || "New chat"}</span>
            </Button>
          ))}
        </div>
        {!matches.length && <p role="status" className="p-4 text-center text-muted-foreground">No matching chats</p>}
      </DialogContent>
    </Dialog>
  )
}
