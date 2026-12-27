const policy = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; connect-src 'none'; object-src 'none'; frame-src 'none'; worker-src 'none'; base-uri 'none'; form-action 'none'"

export function ArtifactFrame({ code, language }: { code: string; language: string }) {
  const content = language === "javascript" || language === "js"
    ? `<body><script>${code.replace(/<\/script/gi, "<\\/script")}</script></body>`
    : code
  const wrappedDoc = `<!doctype html><meta http-equiv="Content-Security-Policy" content="${policy}"><meta charset="utf-8"><style>:root{color-scheme:light;background:Canvas;color:CanvasText}</style>${content}`
  return (
    <iframe title="Interactive preview" className="block size-full border-0 bg-background"
      sandbox="allow-scripts" referrerPolicy="no-referrer" srcDoc={wrappedDoc} />
  )
}
