import { lazy, Suspense, useEffect, useState } from "react"
import { api } from "@/api/client"
import type { WorkspaceRef } from "@/api/types"
import { ArtifactFrame } from "@/components/chat/ArtifactFrame"
import { ImageViewport, useImageZoom } from "@/components/chat/ImagePreview"
import { DownloadLink, PreviewDialog } from "@/components/chat/PreviewDialog"
import { Button } from "@/components/ui/button"
import { previewKind } from "./fileTypes"

const MarkdownAnswer = lazy(() => import("@/components/chat/MarkdownAnswer"))

function HtmlPreview({ code }: { code: string }) {
  const [running, setRunning] = useState(false)
  return (
    <div className="flex h-full flex-col">
      <div className="flex justify-end border-b bg-muted/30 p-2">
        <Button size="sm" variant={running ? "outline" : "default"} onClick={() => setRunning(!running)}>
          {running ? "Stop" : "Run preview"}
        </Button>
      </div>
      {running ? <ArtifactFrame code={code} language="html" /> : <SourceText text={code} />}
    </div>
  )
}

function SourceText({ text }: { text: string }) {
  return <pre className="overflow-auto p-4 font-mono text-sm">{text}</pre>
}

interface Props { path: string; workspace?: WorkspaceRef }

function DocumentPreview({ path, workspace, source }: Props & { source: string }) {
  const [text, setText] = useState<string>()
  const [failed, setFailed] = useState(false)
  useEffect(() => {
    const controller = new AbortController()
    const { signal } = controller
    async function load() {
      const response = await fetch(source, { signal })
      if (!response.ok) throw new Error()
      const content = await response.text()
      if (!signal.aborted) setText(content)
    }
    void load().catch(() => { if (!signal.aborted) setFailed(true) })
    return () => controller.abort()
  }, [source])

  if (failed) return <p role="alert" className="p-4 text-muted-foreground">Couldn’t load this file. Try downloading it.</p>
  if (text === undefined) return <p role="status" className="p-4">Loading file…</p>
  const kind = previewKind(path)
  if (kind === "html") return <HtmlPreview code={text} />
  if (kind === "markdown") return (
    <div className="mx-auto max-w-3xl p-5">
      <Suspense fallback={<SourceText text={text} />}><MarkdownAnswer workspace={workspace} text={text} live={false} /></Suspense>
    </div>
  )
  return <SourceText text={text} />
}

export function FilePreview({ path, close, workspace }: Props & { close: () => void }) {
  const kind = previewKind(path)
  const { zoom, controls } = useImageZoom()
  const source = api.source(path, workspace)
  const name = path.split("/").at(-1) ?? path
  return (
    <PreviewDialog title={name} close={close} actions={<>
      {kind === "image" && controls}
      <DownloadLink href={api.download(path, workspace)} name={name} />
    </>}>
      {kind === "image" ? <ImageViewport src={api.preview(path, workspace)} alt={name} zoom={zoom} /> :
        kind === "video" ? <video controls preload="metadata" src={api.media(path, workspace)} className="size-full" /> :
        kind === "audio" ? (
          <div className="grid h-full place-items-center p-4">
            <audio controls preload="metadata" src={api.media(path, workspace)} className="w-full max-w-lg" />
          </div>
        ) : <DocumentPreview key={source} source={source} workspace={workspace} path={path} />}
    </PreviewDialog>
  )
}
