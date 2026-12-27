import { useState, type AnchorHTMLAttributes } from "react"
import { Eye } from "lucide-react"
import { Streamdown, defaultRemarkPlugins } from "streamdown"
import "streamdown/styles.css"
import { FilePreview } from "@/components/sandbox/FilePreview"
import { previewKind } from "@/components/sandbox/fileTypes"
import { Button } from "@/components/ui/button"
import { ImagePreview, InsideLink } from "./ImagePreview"
import { useMarkdownPlugins } from "./markdownPlugins"
import { remarkSandboxLinks, workspaceApiPath } from "./sandboxLinks"

const remarkPlugins = [...Object.values(defaultRemarkPlugins), remarkSandboxLinks]

type LinkProps = AnchorHTMLAttributes<HTMLAnchorElement> & { node?: unknown }

function MarkdownLink({ href, target, rel, node: _node, children, ...props }: LinkProps) {
  const [open, setOpen] = useState(false)
  const path = href && workspaceApiPath(href, "download")
  return (
    <>
      <a {...props} href={href}
        download={path ? "" : undefined}
        target={path ? undefined : target}
        rel={path ? undefined : rel}
        className="font-medium text-foreground underline underline-offset-4 hover:opacity-80">
        <InsideLink value>{children}</InsideLink>
      </a>
      {path && previewKind(path) && <>
        <Button variant="ghost" size="icon-xs" className="ml-1 align-middle" aria-label={`Preview ${path}`}
          title="Preview" onClick={() => setOpen(true)}><Eye /></Button>
        {open && <FilePreview path={path} close={() => setOpen(false)} />}
      </>}
    </>
  )
}

const components = { img: ImagePreview, a: MarkdownLink }

export default function MarkdownAnswer({ text, live }: { text: string; live: boolean }) {
  const plugins = useMarkdownPlugins(text)
  return (
    <Streamdown className="markdown-answer min-w-0 space-y-3 [--text-sm:0.875rem] text-sm leading-relaxed [overflow-wrap:anywhere]"
      mode={live ? "streaming" : "static"} isAnimating={live}
      tableMaxHeight={0}
      animated={live && !matchMedia("(prefers-reduced-motion: reduce)").matches}
      remarkPlugins={remarkPlugins} components={components}
      plugins={plugins} controls={{ code: { copy: true, download: true }, table: { copy: true, download: true, fullscreen: true } }}>
      {text}
    </Streamdown>
  )
}
