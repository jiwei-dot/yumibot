# gatewayd

Run one gateway process per database. Give its OS user a private writable directory and inject the following settings into that process. Keep the master key stable across restarts. Restarting invalidates all leases.

| Environment variable | Meaning |
| --- | --- |
| `GATEWAY_MASTER_KEY` | Required, standard base64 encoding of 32 random bytes. Used only for gateway storage. |
| `GATEWAY_CONTROL_SECRET` | Required, separate high-entropy bearer secret of at least 32 bytes shared with the C1 client. |
| `GATEWAY_DB` | Defaults to `gateway.db` in the working directory. Protect the accompanying WAL and shared memory files too. |
| `GATEWAY_CONTROL_ADDR` | Defaults to `127.0.0.1:9091`. Only IPv4 loopback is accepted. |
| `GATEWAY_PROXY_ADDR` | Defaults to `127.0.0.1:9090`. For containers, bind to the dedicated private gateway interface and restrict network access to the sandboxes. |
| `GATEWAY_UPSTREAM_HOSTS` | Comma-separated exact HTTPS hostnames, replacing the defaults in main.go. Include any OAuth token hosts. |
| `GATEWAY_<ENGINE>_TOKEN_URL`, `GATEWAY_<ENGINE>_CLIENT_ID` | Optional standard public-client refresh grant for CLAUDE, CODEX or GROK. Custom providers implement oauth.Refresher. |

## C1

Send `Authorization: Bearer <control secret>` on every request. Success returns a JSON DTO or 204 for a mutation with no result. Send secrets only in the write-only credential object from a trusted provisioning client. Use opaque account IDs such as UUIDs and keep names, IDs and base URLs free of secrets.

| Method and path | Body |
| --- | --- |
| POST /control/leases | LeaseRequest with a TTL of 1–3600 seconds. Issue parents first. |
| POST /control/leases/verify | `{"token":"…","required_scope":"gateway_proxy"}` |
| POST /control/leases/revoke-tree | `{"turn_id":"…"}` |
| PUT /control/quotas/{user_id} | UserQuota |
| POST /control/usage/query | UsageFilter. Times use a half-open interval. |
| PUT /control/pools/{id} | `{"name":"Primary"}` |
| PUT /control/accounts/{id} | Account definition shown below. Omit credential on a metadata edit. A new destination, engine or auth kind requires a replacement credential. |

Both collections also support GET for listing, POST with an explicit id, and DELETE by id. Higher numeric priority wins within an auth kind. Equal priorities rotate. Healthy subscriptions precede API accounts. Account history survives deletion.

```json
{
  "pool_id": "primary",
  "engine_family": "codex",
  "auth_kind": "api_key",
  "priority": 10,
  "base_url": "https://api.openai.com",
  "metadata": {"reserve_micros": 100000},
  "credential": {"api_key": "<provision privately>"}
}
```

For an `oauth_subscription`, supply `access_token`, `refresh_token` and RFC 3339 `expires_at` in the credential object. An account with no working refresh adapter enters cooldown when renewal is needed.

## C3 and accounting

Use POST with a scoped turn lease in the bearer, X-Api-Key or X-Goog-Api-Key header. Supported paths cover Anthropic messages and token counting, OpenAI and xAI responses and chat completions, and Gemini model generation, streaming and token counting. The request body limit is 16 MiB. Duplicate Idempotency-Key values in a turn return 409. Provider rejection retries share a model request ID and create separate attempts.

Sync a quota before the first call. Zero means no allowance. The rolling minute counts attempts including failover. API spend is attributed to the UTC day of reservation and the entire root tree. A limit violation revokes that tree.

Set each API account's positive `reserve_micros` to a conservative per-call upper bound for all models available on that account. The example amount is illustrative. Enforce corresponding provider-side limits. The gateway cannot predict or undo a provider charge above the configured bound. If it observes an overrun it records the bill, revokes the tree and marks the account unhealthy.

Settlement uses provider `usage.cost_micros` when present, then complete token counts with both optional metadata prices `input_micros_per_million` and `output_micros_per_million`. Without usable billing, a successful or interrupted API stream consumes the reservation. Rejections release it. Unfinished holds survive crashes to avoid silently restoring potentially spent budget. Subscription calls consume no API budget.
