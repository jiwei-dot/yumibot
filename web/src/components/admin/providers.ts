import { Claude, Gemini, OpenAI, XAI } from "./ProviderIcons"

export const providers = [
  { id: "claude", name: "Claude Code", url: "https://api.anthropic.com", icon: Claude },
  { id: "codex", name: "Codex / OpenAI", url: "https://api.openai.com",
    subscriptionUrl: "https://chatgpt.com/backend-api/codex", icon: OpenAI },
  { id: "grok", name: "Grok / xAI", url: "https://api.x.ai", icon: XAI },
  { id: "gemini", name: "Gemini", url: "https://generativelanguage.googleapis.com",
    subscriptionUrl: "https://cloudcode-pa.googleapis.com", icon: Gemini },
]

export type Provider = typeof providers[number]
