import { createContext, useContext } from "react"
import type { ProjectedResponse } from "@/api/types"
import type { VisualPhase } from "@/components/ui/iridescent-frame"

export type DesktopMode = "closed" | "theater" | "pip"

export interface WorkspaceBridgeValue {
  desktopMode: DesktopMode
  reportChatPhase: (phase: VisualPhase) => void
  copilotHost: HTMLElement | null
  openDesktop: (options?: { interactive?: boolean }) => void
  openFiles: () => void
  takeOver: (turnId: string) => void
  releaseControl: () => void
  registerSnip: (receive: (file: File) => void) => () => void
  reportActivity: (update: ProjectedResponse) => void
  reconcileActivity: () => void
}

const noop = () => {}

export const defaultWorkspaceBridge: WorkspaceBridgeValue = {
  desktopMode: "closed",
  reportChatPhase: noop,
  copilotHost: null,
  openDesktop: noop,
  openFiles: noop,
  takeOver: noop,
  releaseControl: noop,
  registerSnip: () => noop,
  reportActivity: noop,
  reconcileActivity: noop,
}

export const WorkspaceBridgeContext = createContext<WorkspaceBridgeValue>(defaultWorkspaceBridge)

export function useWorkspaceBridge() {
  return useContext(WorkspaceBridgeContext)
}
