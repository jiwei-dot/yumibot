import { AudioLines, ChartNoAxesColumn, Cpu, Gauge, Network, PanelsTopLeft, Settings, ShieldCheck, Users } from "lucide-react"
import { providers } from "@/components/providers/providers"

export const tabs = [
  { adminOnly: false, label: "General", icon: Settings, group: "", rows: [
    ["theme", "Theme", "appearance light dark system"],
  ] },
  { id: "my-usage", adminOnly: false, label: "Usage & limits", icon: Gauge, group: "", rows: [
    ["windows", "Rolling limits", "personal quota remaining reserved release"],
    ["today", "Today’s usage", "cached reasoning tokens"],
  ] },
  { adminOnly: true, label: "Providers", icon: PanelsTopLeft, group: "Workspace", rows: [
    ...providers.map(p => [p.engine, p.name, [p.subtitle, p.login.label, "connected accounts"].join(" ")]),
    ["models", "Models", "custom model IDs hide show filter"],
    ["order", "Auto routing", "auto provider order default fallback priority engines"],
    ...providers.flatMap(p => [
      [`${p.engine}:key`, `${p.name} API key`, p.subtitle ? `${p.subtitle} API key credentials` : "credentials"],
      [`${p.engine}:advanced`, `${p.name} connection options`, "advanced base URL request reserve"],
    ]),
    ["pools", "Account pools", "advanced add pool"],
  ] },
  { adminOnly: true, label: "Access", icon: ShieldCheck, group: "Workspace", rows: [
    ["selection", "Model selection", "chat permissions"],
    ["details", "Execution details", "steps"],
    ["agents", "Multiple agents", "delegate"],
  ] },
  { adminOnly: true, label: "Users & quotas", icon: Users, group: "Workspace", rows: [
    ["invites", "Invite codes", "invite links registration new accounts"],
    ["daily", "Daily API budget", "default limits spending"],
    ["task", "API budget per task", "default limits spending"],
    ["rate", "Request limit", "default limits rate per minute"],
    ["personal", "Personal limits", "user budget overrides"],
  ] },
  { adminOnly: true, label: "Usage", icon: ChartNoAxesColumn, group: "Workspace", rows: [
    ["cost", "API cost", "workspace usage spending"],
    ["input", "Input tokens", "workspace usage"],
    ["output", "Output tokens", "workspace usage"],
    ["attempts", "Recent attempts", "requests status"],
  ] },
  { adminOnly: true, label: "Live voice", icon: AudioLines, group: "Workspace", rows: [
    ["enabled", "Enable realtime multimodal Live", "voice video audio"],
    ["provider", "Voice provider", "Qwen Omni Realtime DashScope"],
    ["model", "Realtime model", "qwen3.8-omni-flash-realtime"],
    ["endpoint", "WebSocket endpoint", "Beijing Singapore workspace URL"],
    ["key", "Live API key", "credentials DashScope"],
    ["voice", "Voice", "Tina Cindy Raymond Zane Katerina"],
    ["invited", "Allow invited users", "live voice access"],
    ["test", "Test connection", "realtime latency"],
    ["guardrails", "Cost & silence guardrails", "daily budget cap idle sleep screenshot interval server VAD threshold"],
  ] },
  { adminOnly: true, label: "Runtime", icon: Cpu, group: "Infrastructure", rows: [
    ["memory", "Memory", "cloud computers GB"],
    ["cpus", "CPU limit", "cloud computers processors"],
    ["pause", "Pause when idle", "cloud computers minutes"],
    ["stop", "Stop when idle", "cloud computers minutes"],
    ["skills", "Skills folder", "advanced directory"],
  ] },
  { adminOnly: true, label: "Network", icon: Network, group: "Infrastructure", rows: [
    ["proxy", "Outbound proxy", "provider connections"],
    ["hosts", "Additional allowed domains", "provider connections hosts"],
    ["domains", "Default domains", "built-in hosts"],
  ] },
] as const

export type Tab = typeof tabs[number]["label"]
export type Destination = { tab: Tab; target?: string }

export function visibleTabs(isAdmin: boolean) {
  return tabs.filter(tab => isAdmin || !tab.adminOnly)
}

export function matches(query: string, available: ReturnType<typeof visibleTabs>) {
  const term = query.trim().toLowerCase()
  return available.flatMap(({ label: tab, group, rows }) => [
    { tab, title: tab, target: undefined, keywords: group },
    ...rows.map(([target, title, keywords]) => ({ tab, title, target, keywords })),
  ]).filter(row => (row.title + " " + row.keywords).toLowerCase().includes(term))
}
