import { createContext, useContext } from "react"
import type { ProjectedResponse, WorkspaceRef } from "@/api/types"

export type DesktopMode = "closed" | "theater" | "pip"

export interface WorkspaceBridgeValue {
  desktopMode: DesktopMode
  copilotHost: HTMLElement | null
  activeWorkspace?: WorkspaceRef
  openDesktop: (options?: { interactive?: boolean }) => void
  openFiles: () => void
  openDevices?: (trigger?: HTMLElement) => void
  takeOver: (turnId: string) => void
  releaseControl: () => void
  registerSnip: (receive: (file: File) => void) => () => void
  reportActivity: (update: ProjectedResponse) => void
  reconcileActivity: () => void
}

const noop = () => {}

export const defaultWorkspaceBridge: WorkspaceBridgeValue = {
  desktopMode: "closed",
  copilotHost: null,
  activeWorkspace: undefined,
  openDesktop: noop,
  openFiles: noop,
  openDevices: noop,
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
