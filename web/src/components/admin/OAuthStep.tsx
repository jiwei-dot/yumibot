import { useState } from "react"
import { ArrowUpRight, Check, Copy, LoaderCircle } from "lucide-react"
import type { OAuthStartResult } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"

interface Props {
  flow: OAuthStartResult
  busy: boolean
  autoCallback?: boolean
  cancel: () => void
}

function UserCode({ code }: { code: string }) {
  const [copy, setCopy] = useState<"Copy" | "Copied" | "Failed">("Copy")

  async function copyCode() {
    try {
      await navigator.clipboard.writeText(code)
      setCopy("Copied")
    } catch {
      setCopy("Failed")
    }
  }

  return (
    <div className="space-y-1 text-center">
      <p className="text-xs leading-[18px] text-muted-foreground">Enter this code on the sign-in page</p>
      <div className="flex items-center justify-center gap-2">
        <code className="font-mono text-lg font-semibold tracking-[0.2em] wrap-anywhere select-all">{code}</code>
        <Button type="button" variant="ghost" size="icon-sm" onClick={copyCode}
          title={copy === "Copied" ? "Copied" : "Copy code"} aria-label={copy === "Copied" ? "Copied" : "Copy code"}>
          {copy === "Copied" ? <Check /> : <Copy />}
        </Button>
      </div>
      {copy === "Failed" && <p role="alert" className="text-xs text-destructive">Select and copy the code manually.</p>}
    </div>
  )
}

export function OAuthStep({ flow, busy, autoCallback, cancel }: Props) {
  const device = flow.mode === "device"
  const url = device ? flow.verification_uri : flow.authorize_url
  const placeholder = flow.callback_kind === "url"
    ? "Paste the redirect URL after signing in" : "Paste the code shown after signing in"

  return (
    <div className="grid gap-3">
      {device && flow.user_code && <UserCode code={flow.user_code} />}
      <Button asChild className={device ? "justify-self-center" : "justify-self-start"}>
        <a href={url} target="_blank" rel="noopener noreferrer">Open sign-in page <ArrowUpRight /></a>
      </Button>
      {!device && flow.callback_kind === "url" && <p className="text-xs leading-[18px] text-muted-foreground">
        {autoCallback
          ? "After authorizing, YumiBot connects automatically. You can also paste the redirect URL below."
          : "After authorizing, copy the full redirect URL from your browser’s address bar (even if the page fails to load) and paste it below."}
      </p>}
      {device ? <p role="status" className="flex items-center justify-center gap-2 text-xs leading-[18px] text-muted-foreground">
        <LoaderCircle className="size-3.5 shrink-0 motion-safe:animate-spin" />Waiting for browser confirmation…
      </p> : <Input name="callback" type="password" autoComplete="off" aria-label={placeholder}
        placeholder={placeholder} required pattern=".*\S.*" disabled={busy} />}
      <div className={device ? "justify-self-center" : "flex justify-end gap-2"}>
        <Button type="button" variant="ghost" onClick={cancel}>Cancel</Button>
        {!device && <Button type="submit" disabled={busy}>{busy ? "Connecting…" : "Connect"}</Button>}
      </div>
    </div>
  )
}
