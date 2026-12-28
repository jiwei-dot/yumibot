import type { WorkspaceRef, WorkspaceSelection } from "@/api/types"

export const noWorkspace: WorkspaceRef = { kind: "none" }

export function workspaceLabel(workspace?: WorkspaceRef) {
  if (workspace?.kind === "none") return "No workspace"
  if (workspace?.kind === "cloud") return `Cloud · ${workspace.name || workspace.id}`
  if (workspace?.kind === "local") {
    return `${workspace.device_name || "Local"} · ${workspace.name || workspace.root_id}${workspace.online ? "" : " (Offline)"}`
  }
  return "Default workspace"
}

// Creation accepts identifiers only. Display metadata comes from the server.
export function workspaceSelection({ kind, id, device_id, root_id }: WorkspaceRef): WorkspaceSelection {
  if (kind === "local") return { kind, device_id, root_id }
  if (kind === "cloud") return { kind, id }
  return { kind }
}
