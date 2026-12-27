import { useEffect, useState } from "react"
import type { CustomRendererProps } from "streamdown"
import { ArtifactBlock } from "./ArtifactBlock"

export function SvgBlock(props: CustomRendererProps) {
  const [url, setUrl] = useState<string>()
  const { code, isIncomplete } = props
  useEffect(() => {
    if (isIncomplete) return
    const src = URL.createObjectURL(new Blob([code], { type: "image/svg+xml" }))
    setUrl(src)
    return () => URL.revokeObjectURL(src)
  }, [code, isIncomplete])

  return <ArtifactBlock {...props} svgUrl={isIncomplete ? undefined : url} />
}
