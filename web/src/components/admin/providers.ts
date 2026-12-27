import type { Engine, OAuthMode, Pool } from "@/api/types"

export interface Provider {
  engine: Engine
  name: string
  subtitle?: string
  apiUrl?: string
  login?: { mode: OAuthMode; label: string }
}

export const providers: Provider[] = [
  { engine: "claude", name: "Claude Code", apiUrl: "https://api.anthropic.com",
    login: { mode: "pkce", label: "Sign in with Claude" } },
  { engine: "codex", name: "Codex", apiUrl: "https://api.openai.com",
    login: { mode: "device", label: "Continue with ChatGPT" } },
  { engine: "grok", name: "Grok", apiUrl: "https://api.x.ai",
    login: { mode: "device", label: "Sign in with Grok" } },
  { engine: "antigravity", name: "Antigravity", subtitle: "Gemini subscription",
    login: { mode: "code", label: "Sign in with Google" } },
  { engine: "gemini", name: "Gemini API", apiUrl: "https://generativelanguage.googleapis.com" },
]

export interface ConnectionProps {
  provider: Provider
  pools: Pool[]
  ensurePool: (id?: string) => Promise<string>
  saved: () => void
}
