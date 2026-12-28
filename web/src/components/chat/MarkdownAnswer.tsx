import { createContext, useContext, useState, type AnchorHTMLAttributes, type ComponentProps } from "react"
import { Eye } from "lucide-react"
import { Streamdown, defaultRemarkPlugins } from "streamdown"
import "streamdown/styles.css"
import { api } from "@/api/client"
import type { WorkspaceRef } from "@/api/types"
import { useWorkspaceBridge } from "@/components/layout/WorkspaceBridge"
import { FilePreview } from "@/components/sandbox/FilePreview"
import { previewKind } from "@/components/sandbox/fileTypes"
import { Button } from "@/components/ui/button"
import { ImagePreview, InsideLink } from "./ImagePreview"
import { useMarkdownPlugins } from "./markdownPlugins"
import { remarkSandboxLinks, workspaceApiPath } from "./sandboxLinks"

const remarkPlugins = [...Object.values(defaultRemarkPlugins), remarkSandboxLinks]

const MarkdownWorkspace = createContext<WorkspaceRef | undefined>(undefined)

function MarkdownImage(props: ComponentProps<typeof ImagePreview>) {
  const workspace = useContext(MarkdownWorkspace)
  const path = props.src && workspaceApiPath(props.src, "preview")
  if (!path) return <ImagePreview {...props} />
  return <ImagePreview {...props} src={api.preview(path, workspace)} downloadUrl={api.download(path, workspace)} />
}

type LinkProps = AnchorHTMLAttributes<HTMLAnchorElement> & { node?: unknown }

function MarkdownLink({ href, target, rel, node: _node, children, ...props }: LinkProps) {
  const workspace = useContext(MarkdownWorkspace)
  const [open, setOpen] = useState(false)
  const path = href && workspaceApiPath(href, "download")
  return (
    <>
      <a {...props} href={path ? api.download(path, workspace) : href}
        download={path ? "" : undefined}
        target={path ? undefined : target}
        rel={path ? undefined : rel}
        className="font-medium text-foreground underline underline-offset-4 hover:opacity-80">
        <InsideLink value>{children}</InsideLink>
      </a>
      {path && previewKind(path) && <>
        <Button variant="ghost" size="icon-xs" className="ml-1 align-middle" aria-label={`Preview ${path}`}
          title="Preview" onClick={() => setOpen(true)}><Eye /></Button>
        {open && <FilePreview workspace={workspace} path={path} close={() => setOpen(false)} />}
      </>}
    </>
  )
}

const components = { img: MarkdownImage, a: MarkdownLink }

export default function MarkdownAnswer({ text, live, workspace }: { text: string; live: boolean; workspace?: WorkspaceRef }) {
  const { activeWorkspace } = useWorkspaceBridge()
  const plugins = useMarkdownPlugins(text)
  return (
    <MarkdownWorkspace value={workspace ?? activeWorkspace}>
      <Streamdown className="markdown-answer min-w-0 space-y-3 [--text-sm:0.875rem] text-sm leading-relaxed [overflow-wrap:anywhere]"
        mode={live ? "streaming" : "static"} isAnimating={live}
        tableMaxHeight={0}
        animated={live && !matchMedia("(prefers-reduced-motion: reduce)").matches}
        remarkPlugins={remarkPlugins} components={components}
        plugins={plugins} controls={{ code: { copy: true, download: true }, table: { copy: true, download: true, fullscreen: true } }}>
        {text}
      </Streamdown>
    </MarkdownWorkspace>
  )
}
