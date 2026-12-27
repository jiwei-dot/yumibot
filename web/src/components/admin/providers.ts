import { Asterisk, Orbit, Sparkles, SquareTerminal } from "lucide-react"

export const providers = [
  { id: "claude", name: "Claude Code", url: "https://api.anthropic.com",
    icon: Asterisk, color: "bg-orange-500/10 text-orange-600 dark:text-orange-400" },
  { id: "codex", name: "Codex / OpenAI", url: "https://api.openai.com",
    subscriptionUrl: "https://chatgpt.com/backend-api/codex",
    icon: SquareTerminal, color: "bg-emerald-500/10 text-emerald-700 dark:text-emerald-400" },
  { id: "grok", name: "Grok / xAI", url: "https://api.x.ai",
    icon: Orbit, color: "bg-foreground/5 text-foreground" },
  { id: "gemini", name: "Gemini", url: "https://generativelanguage.googleapis.com",
    icon: Sparkles, color: "bg-blue-500/10 text-blue-600 dark:text-blue-400" },
]

export type Provider = typeof providers[number]
