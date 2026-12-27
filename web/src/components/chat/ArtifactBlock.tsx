import { useState } from "react"
import { Download, Maximize2, Play, Square } from "lucide-react"
import { CodeBlock, CodeBlockCopyButton, type CustomRendererProps } from "streamdown"
import { Button } from "@/components/ui/button"
import { ArtifactFrame } from "./ArtifactFrame"
import { ImageViewport, useImageZoom } from "./ImagePreview"
import { PreviewDialog } from "./PreviewDialog"

interface Props extends CustomRendererProps {
  svgUrl?: string
}

function downloadSource(code: string, language: string) {
  const link = document.createElement("a")
  link.download = "artifact." + (language === "javascript" ? "js" : language)
  link.href = URL.createObjectURL(new Blob([code], { type: "application/octet-stream" }))
  link.click()
  setTimeout(() => URL.revokeObjectURL(link.href), 1000)
}

export function ArtifactBlock(props: Props) {
  // Approval belongs to this exact source. Never run later edits automatically.
  if (props.isIncomplete) return <CodeBlock code={props.code} language={props.language} isIncomplete />
  return <CompleteArtifact key={props.code} {...props} />
}

function CompleteArtifact({ code, language, svgUrl }: Props) {
  const svg = language === "svg"
  const [view, setView] = useState<"code" | "preview" | "run">(svg ? "preview" : "code")
  const [fullscreen, setFullscreen] = useState(false)
  const { zoom, controls } = useImageZoom()
  const running = view === "run"
  const stop = () => setView(svg ? "preview" : "code")
  const interactive = svg && /<script\b/i.test(code)
  const toolbar = (
    <div className="flex flex-wrap items-center gap-1 border-b border-border/40 bg-muted/20 px-2.5 py-1">
      <div className="flex gap-1 rounded-lg bg-muted p-0.5">
        {svg && <Button size="xs" variant={view === "preview" ? "outline" : "ghost"}
          aria-pressed={view === "preview"} onClick={stop}>Preview</Button>}
        <Button size="xs" variant={view === "code" ? "outline" : "ghost"}
          aria-pressed={view === "code"} onClick={() => setView("code")}>Code</Button>
      </div>
      <span className="mr-auto ml-1 font-mono text-xs text-muted-foreground">{language}</span>
      {view === "code" && <CodeBlockCopyButton code={code} />}
      {!svg && !running && <Button size="sm" onClick={() => setView("run")}><Play />Run preview</Button>}
      {running && <Button variant="outline" size="sm" onClick={stop}><Square />Stop</Button>}
      {view === "preview" && controls}
      {!fullscreen && <Button size="icon-sm" variant="ghost" title="Fullscreen" aria-label="Fullscreen"
        onClick={() => setFullscreen(true)}><Maximize2 /></Button>}
      <Button size="icon-sm" variant="ghost" title="Download original" aria-label="Download original"
        onClick={() => downloadSource(code, language)}><Download /></Button>
    </div>
  )
  const panel = (
    <div className={fullscreen ? "flex h-full flex-col" : "overflow-hidden rounded-xl border border-border/60 bg-card/50"}>
      {toolbar}
      {view === "preview" && interactive && (
        <div className="flex items-center justify-between gap-2 border-b border-border/40 px-3 py-1 text-xs text-muted-foreground">
          Scripts are off
          <Button variant="ghost" size="xs" onClick={() => setView("run")}><Play />Run interactive</Button>
        </div>
      )}
      {view === "code" ? (
        <div className="artifact-source overflow-auto">
          <CodeBlock code={code} language={language} />
        </div>
      ) : (
        <div className={fullscreen ? "min-h-0 flex-1" : "h-[min(26rem,60dvh)]"}>
          {running ? <ArtifactFrame code={code} language={language} /> :
            svgUrl && <ImageViewport src={svgUrl} alt="SVG preview" zoom={zoom} />}
        </div>
      )}
    </div>
  )

  if (!fullscreen) return panel
  return (
    <PreviewDialog title={language.toUpperCase()} close={() => { stop(); setFullscreen(false) }}>
      {panel}
    </PreviewDialog>
  )
}
