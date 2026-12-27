import { ChartNoAxesColumn, Cpu, Network, PanelsTopLeft, Settings, ShieldCheck, Users } from "lucide-react"
import { providers } from "@/components/providers/providers"

export const tabs = [
  { label: "General", icon: Settings, group: "", rows: [
    ["theme", "Theme", "appearance light dark system"],
  ] },
  { label: "Providers", icon: PanelsTopLeft, group: "Workspace", rows: [
    ...providers.map(p => [p.engine, p.name, [p.subtitle, p.login.label, "connected accounts"].join(" ")]),
    ["models", "Models", "custom model IDs hide show filter"],
    ["order", "Auto routing", "auto provider order default fallback priority engines"],
    ...providers.flatMap(p => [
      [`${p.engine}:key`, `${p.name} API key`, p.subtitle ? `${p.subtitle} API key credentials` : "credentials"],
      [`${p.engine}:advanced`, `${p.name} connection options`, "advanced base URL request reserve"],
    ]),
    ["pools", "Account pools", "advanced add pool"],
  ] },
  { label: "Access", icon: ShieldCheck, group: "Workspace", rows: [
    ["selection", "Model selection", "chat permissions"],
    ["details", "Execution details", "steps"],
    ["agents", "Multiple agents", "delegate"],
  ] },
  { label: "Users & quotas", icon: Users, group: "Workspace", rows: [
    ["invites", "Invite codes", "invite links registration new accounts"],
    ["daily", "Daily API budget", "default limits spending"],
    ["task", "API budget per task", "default limits spending"],
    ["rate", "Request limit", "default limits rate per minute"],
    ["personal", "Personal limits", "user budget overrides"],
  ] },
  { label: "Usage", icon: ChartNoAxesColumn, group: "Workspace", rows: [
    ["cost", "API cost", "workspace usage spending"],
    ["input", "Input tokens", "workspace usage"],
    ["output", "Output tokens", "workspace usage"],
    ["attempts", "Recent attempts", "requests status"],
  ] },
  { label: "Runtime", icon: Cpu, group: "Infrastructure", rows: [
    ["memory", "Memory", "cloud computers GB"],
    ["cpus", "CPU limit", "cloud computers processors"],
    ["pause", "Pause when idle", "cloud computers minutes"],
    ["stop", "Stop when idle", "cloud computers minutes"],
    ["skills", "Skills folder", "advanced directory"],
  ] },
  { label: "Network", icon: Network, group: "Infrastructure", rows: [
    ["proxy", "Outbound proxy", "provider connections"],
    ["hosts", "Additional allowed domains", "provider connections hosts"],
    ["domains", "Default domains", "built-in hosts"],
  ] },
] as const

export type Tab = typeof tabs[number]["label"]
export type Destination = { tab: Tab; target?: string }

export function matches(query: string) {
  const term = query.trim().toLowerCase()
  return tabs.flatMap(({ label: tab, group, rows }) => [
    { tab, title: tab, target: undefined, keywords: group },
    ...rows.map(([target, title, keywords]) => ({ tab, title, target, keywords })),
  ]).filter(row => (row.title + " " + row.keywords).toLowerCase().includes(term))
}
