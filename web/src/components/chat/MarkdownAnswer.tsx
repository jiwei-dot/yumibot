import { useEffect, useState, type AnchorHTMLAttributes, type ImgHTMLAttributes } from "react"
import { Streamdown, defaultRemarkPlugins, type PluginConfig } from "streamdown"
import "streamdown/styles.css"
import { remarkSandboxLinks } from "./sandboxLinks"

const remarkPlugins = [...Object.values(defaultRemarkPlugins), remarkSandboxLinks]

function MarkdownImage({ className, ...props }: ImgHTMLAttributes<HTMLImageElement>) {
  return (
    <img {...props} loading="lazy"
      className={className ?? "my-2 block max-h-[480px] max-w-full rounded-xl border border-border/60 bg-muted/20 object-contain"} />
  )
}

function MarkdownLink({ href, target, rel, ...props }: AnchorHTMLAttributes<HTMLAnchorElement>) {
  const isDownload = typeof href === "string" && href.startsWith("/api/sandbox/download?")
  return (
    <a {...props} href={href}
      download={isDownload ? "" : undefined}
      target={isDownload ? undefined : target}
      rel={isDownload ? undefined : rel}
      className="font-medium text-foreground underline underline-offset-4 hover:opacity-80" />
  )
}

const components = { img: MarkdownImage, a: MarkdownLink }

// Keep Shiki off the path for ordinary prose and load it at the first code fence.
export default function MarkdownAnswer({ text, live }: { text: string; live: boolean }) {
  const [plugins, setPlugins] = useState<PluginConfig>()
  const hasCode = /`{3}|~{3}/.test(text)
  useEffect(() => {
    if (!hasCode) return
    void import("@streamdown/code").then(({ code }) => setPlugins({ code })).catch(() => {
      // A failed optional highlight download still leaves readable, copyable code.
    })
  }, [hasCode])

  return (
    <Streamdown className="min-w-0 space-y-3 [--text-sm:0.875rem] text-sm leading-relaxed [overflow-wrap:anywhere]"
      mode={live ? "streaming" : "static"} isAnimating={live}
      animated={live && !matchMedia("(prefers-reduced-motion: reduce)").matches}
      remarkPlugins={remarkPlugins} components={components}
      plugins={plugins} controls={{ code: { copy: true, download: false } }}>
      {text}
    </Streamdown>
  )
}
