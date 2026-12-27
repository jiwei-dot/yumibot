import { ExternalLink } from "lucide-react"
import type { OAuthFlow } from "@/api/types"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"

export function OAuthStep({ flow }: { flow: OAuthFlow }) {
  const device = flow.mode === "device"
  const url = device ? flow.verification_uri : flow.authorize_url

  return (
    <div className="grid gap-4">
      <div className="grid justify-items-start gap-3 rounded-xl border bg-muted p-4">
        <p>{device ? "Enter this code on the verification page, then come back and click Complete."
          : <>After approval, “Connection refused” (<code className="break-all">ERR_CONNECTION_REFUSED</code>) on
            localhost or 127.0.0.1 is normal. Copy the full URL from your browser’s address bar and paste it below.
            If you see a code instead, include any <code>#state</code> after it.</>}</p>
        {device && <code className="select-all text-xl font-semibold tracking-widest">{flow.user_code}</code>}
        {url && /^https:\/\//i.test(url) && (
          <Button asChild variant="outline">
            <a href={url} target="_blank" rel="noopener noreferrer">
              {device ? "Open verification page" : "Authorize in browser"} <ExternalLink />
            </a>
          </Button>
        )}
        <p className="text-xs text-muted-foreground">Expires at {new Date(flow.expires_at).toLocaleTimeString()}</p>
      </div>
      {!device && <label>Callback URL or code
        <Input name="callback" className="font-mono tabular-nums" type="password" autoComplete="off" required pattern=".*\S.*" />
      </label>}
    </div>
  )
}
