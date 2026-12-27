import { useEffect, useMemo, useState } from "react"
import { cjk } from "@streamdown/cjk"
import type { PluginConfig } from "streamdown"
import { ArtifactBlock } from "./ArtifactBlock"
import { SvgBlock } from "./SvgBlock"

const basePlugins: PluginConfig = {
  cjk,
  renderers: [
    { language: "svg", component: SvgBlock },
    { language: ["html", "js", "javascript"], component: ArtifactBlock },
  ],
}

async function loadMath() {
  const [{ createMathPlugin }] = await Promise.all([import("@streamdown/math"), import("katex/dist/katex.min.css")])
  const math = createMathPlugin({ singleDollarTextMath: true })
  // The factory exposes parsing options. Pass KaTeX options to its rehype plugin.
  if (Array.isArray(math.rehypePlugin)) {
    const [render, options] = math.rehypePlugin
    math.rehypePlugin = [render, { ...options, trust: false }]
  }
  return math
}

async function loadMermaid() {
  const { createMermaidPlugin } = await import("@streamdown/mermaid")
  return createMermaidPlugin({ config: { securityLevel: "strict" } })
}

const loadCode = () => import("@streamdown/code").then(module => module.code)

function usePlugin<T>(enabled: boolean, load: () => Promise<T>) {
  const [plugin, setPlugin] = useState<T>()
  useEffect(() => {
    if (!enabled || plugin) return
    let active = true
    void load().then(value => {
      if (active) setPlugin(value)
    }).catch(() => { /* Keep the readable source if an optional chunk fails. */ })
    return () => { active = false }
  }, [enabled, load, plugin])
  return enabled ? plugin : undefined
}

export function useMarkdownPlugins(text: string): PluginConfig {
  const code = usePlugin(/(?:`{3,}|~{3,})/.test(text), loadCode)
  const mermaid = usePlugin(/(?:`{3,}|~{3,})[ \t]*mermaid\b/i.test(text), loadMermaid)
  const math = usePlugin(/\$|(?:`{3,}|~{3,})[ \t]*math\b/i.test(text), loadMath)
  return useMemo(() => ({ ...basePlugins, code, mermaid, math }), [code, mermaid, math])
}
