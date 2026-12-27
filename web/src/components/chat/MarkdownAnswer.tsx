import { useEffect, useState } from "react"
import { Streamdown, type PluginConfig } from "streamdown"
import "streamdown/styles.css"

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
      plugins={plugins} controls={{ code: { copy: true, download: false } }}>
      {text}
    </Streamdown>
  )
}
