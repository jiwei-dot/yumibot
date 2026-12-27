import { clsx, type ClassValue } from "clsx"
import { twMerge } from "tailwind-merge"
import { toast } from "sonner"

export function cn(...values: ClassValue[]) {
  return twMerge(clsx(values))
}

export function fileSize(bytes: number) {
  const unit = Math.min(3, Math.floor(Math.log(Math.max(1, bytes)) / Math.log(1024)))
  return (bytes / 1024 ** unit).toLocaleString(undefined, { maximumFractionDigits: 1 }) +
    " " + ["B", "KB", "MB", "GB"][unit]
}

export function reportError(error: unknown) {
  toast.error(error instanceof Error ? error.message : "Something went wrong. Please try again.")
}
