export interface Point { x: number; y: number }

// Pointer coordinates and the canvas rect are both in viewport CSS pixels.
// Only the backing store determines the scale, even on high-DPI displays.
export function crop(canvas: HTMLCanvasElement, start: Point, end: Point) {
  const { left, top, width, height } = canvas.getBoundingClientRect()
  if (!width || !height || !canvas.width || !canvas.height) return null
  const x = (value: number) => Math.max(0, Math.min(canvas.width, Math.round((value - left) * canvas.width / width)))
  const y = (value: number) => Math.max(0, Math.min(canvas.height, Math.round((value - top) * canvas.height / height)))
  const sx = x(Math.min(start.x, end.x))
  const sy = y(Math.min(start.y, end.y))
  const sw = x(Math.max(start.x, end.x)) - sx
  const sh = y(Math.max(start.y, end.y)) - sy
  if (!(sw > 0 && sh > 0)) return null
  return { x: sx, y: sy, width: sw, height: sh }
}

export async function snipFile(canvas: HTMLCanvasElement, region: NonNullable<ReturnType<typeof crop>>) {
  const { x, y, width, height } = region
  const output = document.createElement("canvas")
  output.width = width
  output.height = height
  const context = output.getContext("2d")
  if (!context) throw new Error("Couldn’t capture the desktop.")
  context.drawImage(canvas, x, y, width, height, 0, 0, width, height)
  const blob = await new Promise<Blob | null>(resolve => output.toBlob(resolve, "image/png"))
  if (!blob) throw new Error("Couldn’t encode the screenshot.")
  return new File([blob], `desktop-${Date.now()}.png`, { type: "image/png" })
}
