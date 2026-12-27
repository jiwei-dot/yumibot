import { createContext, useContext, useState, type ImgHTMLAttributes } from "react"
import { Expand, ZoomIn, ZoomOut } from "lucide-react"
import { api } from "@/api/client"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"
import { DownloadLink, PreviewDialog } from "./PreviewDialog"
import { workspaceApiPath } from "./sandboxLinks"

export function useImageZoom() {
  const [zoom, setZoom] = useState(100)
  const controls = (
    <div className="flex items-center gap-0.5">
      <Button variant="ghost" size="icon-sm" aria-label="Zoom out" disabled={zoom <= 25}
        onClick={() => setZoom(zoom - 25)}><ZoomOut /></Button>
      <Button variant="ghost" size="xs" className="min-w-12 tabular-nums" aria-label="Fit" title="Reset to 100%"
        onClick={() => setZoom(100)}>{zoom}%</Button>
      <Button variant="ghost" size="icon-sm" aria-label="Zoom in" disabled={zoom >= 400}
        onClick={() => setZoom(zoom + 25)}><ZoomIn /></Button>
    </div>
  )
  return { zoom, controls }
}

export function ImageViewport({ src, alt, zoom }: { src: string; alt: string; zoom: number }) {
  return (
    <div className="flex size-full overflow-auto bg-muted/20">
      <img src={src} alt={alt} className="m-auto block max-w-none flex-none object-contain"
        style={{ width: zoom + "%", height: zoom + "%" }} />
    </div>
  )
}

function Lightbox({ src, alt, href, close }: { src: string; alt: string; href: string; close: () => void }) {
  const { zoom, controls } = useImageZoom()
  return (
    <PreviewDialog title={alt} close={close} actions={<>{controls}<DownloadLink href={href} /></>}>
      <ImageViewport src={src} alt={alt} zoom={zoom} />
    </PreviewDialog>
  )
}

// A linked thumbnail already has an interactive parent.
export const InsideLink = createContext(false)

interface Props extends ImgHTMLAttributes<HTMLImageElement> {
  downloadUrl?: string
  node?: unknown
}

export function ImagePreview({ src, alt, downloadUrl, className, node: _node, ...props }: Props) {
  const [open, setOpen] = useState(false)
  const linked = useContext(InsideLink)
  if (!src) return null
  const image = (
    <img {...props} src={src} alt={alt ?? ""} loading="lazy"
      className={cn("block max-h-[480px] max-w-full rounded-xl border border-border/60 bg-muted/20 object-contain", className)} />
  )
  if (linked) return image
  const path = workspaceApiPath(src, "preview")
  const href = downloadUrl ?? (path ? api.download(path) : src)
  const label = alt || path || "Image"
  return (
    <span className="group/image relative my-2 block w-fit max-w-full">
      <Button variant="ghost" className="block h-auto max-w-full overflow-hidden rounded-xl p-0 sm:h-auto has-[>svg]:px-0"
        aria-label={`Expand ${label}`} onClick={() => setOpen(true)}>
        {image}
        <Expand className="absolute top-2 right-12 rounded-md bg-background/90 p-1 opacity-0 transition-opacity group-focus-within/image:opacity-100 group-hover/image:opacity-100 size-7" />
      </Button>
      <span className="absolute top-1.5 right-2 rounded-md bg-background/90 opacity-0 transition-opacity group-focus-within/image:opacity-100 group-hover/image:opacity-100">
        <DownloadLink href={href} />
      </span>
      {open && <Lightbox src={src} alt={label} href={href} close={() => setOpen(false)} />}
    </span>
  )
}
