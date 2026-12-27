import { useCallback, useRef, useState, type ClipboardEvent } from "react"
import type { Attachment, Bootstrap, TurnInput } from "@/api/types"
import { reportError } from "@/lib/utils"
import { useModelSelection } from "./useModelSelection"

export interface DraftOptions {
  config: Bootstrap
  running: boolean
  onUpload: (file: File) => Promise<Attachment>
  onSend: (input: TurnInput, attachments?: Attachment[]) => Promise<void>
  onStop: () => Promise<void>
}

interface DraftFile {
  id: number
  file: File
  attachment?: Attachment
}

export function useComposerDraft({ config, running, onUpload, onSend, onStop }: DraftOptions) {
  const [prompt, setPrompt] = useState("")
  const selection = useModelSelection(config)
  const [files, setFiles] = useState<DraftFile[]>([])
  const [busy, setBusy] = useState(false)
  const locked = useRef(false)
  const nextId = useRef(0)
  const uploading = files.filter(item => !item.attachment).length
  const canSend = !busy && !running && !uploading && !!prompt.trim()

  const removeFile = useCallback((id: number) => {
    setFiles(prev => prev.filter(item => item.id !== id))
  }, [])

  const attachFiles = useCallback((list: Iterable<File>) => {
    for (const file of list) {
      const id = ++nextId.current
      setFiles(prev => [...prev, { id, file }])
      onUpload(file).then(attachment => {
        setFiles(prev => prev.map(item => item.id === id ? { ...item, attachment } : item))
      }).catch(error => {
        removeFile(id)
        reportError(error)
      })
    }
  }, [onUpload, removeFile])

  function onPaste(event: ClipboardEvent<HTMLTextAreaElement>) {
    const { items, files } = event.clipboardData
    const pasted = Array.from(items ?? []).flatMap(item => {
      const file = item.kind === "file" && item.getAsFile()
      return file ? [file] : []
    })
    if (!pasted.length && !files?.length) return
    event.preventDefault()
    attachFiles(pasted.length ? pasted : files)
  }

  // Both composers and the inline turn actions share one in-flight request.
  const run = useCallback(async (action: () => Promise<void>) => {
    if (locked.current) return
    locked.current = true
    setBusy(true)
    try {
      await action()
    } catch (error) {
      reportError(error)
    } finally {
      locked.current = false
      setBusy(false)
    }
  }, [])

  function submit() {
    if (!canSend) return
    void run(async () => {
      const attached = files.flatMap(item => item.attachment ?? [])
      setPrompt("")
      setFiles([])
      try {
        await onSend({
          prompt: prompt.trim(),
          ...(selection.selected && { model: selection.selected.key }),
          ...(selection.effort && { effort: selection.effort }),
          ...(attached.length && { attachment_ids: attached.map(f => f.attachment_id) }),
        }, attached)
      } catch (error) {
        setPrompt(prev => prev ? prompt + "\n" + prev : prompt)
        setFiles(prev => [...files, ...prev])
        throw error
      }
    })
  }

  const sendAction = useCallback((input: TurnInput) => run(() => onSend(input)), [onSend, run])
  return {
    prompt, setPrompt, files, uploading, busy, selection, running, canSend,
    attachFiles, removeFile, onPaste, submit, stop: () => run(onStop), sendAction,
  }
}

export type ComposerDraft = ReturnType<typeof useComposerDraft>
