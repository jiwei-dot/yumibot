export function previewKind(path: string) {
  if (/\.(png|jpe?g|gif|webp|avif|svg)$/i.test(path)) return "image"
  if (/\.(mp4|webm)$/i.test(path)) return "video"
  if (/\.(mp3|wav|ogg|m4a)$/i.test(path)) return "audio"
  if (/\.html?$/i.test(path)) return "html"
  if (/\.md$/i.test(path)) return "markdown"
  if (/\.(json|csv|txt)$/i.test(path)) return "text"
  return null
}
