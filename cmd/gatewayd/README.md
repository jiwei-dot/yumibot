# gatewayd

Run one gateway process per database. Give its OS user a private writable directory and inject the following settings into that process. Keep the master key stable across restarts. Restarting invalidates all leases and unfinished OAuth flows.

| Environment variable | Meaning |
| --- | --- |
| `GATEWAY_MASTER_KEY` | Required, standard base64 encoding of 32 random bytes. Used only for gateway storage. |
| `GATEWAY_CONTROL_SECRET` | Required, separate high-entropy bearer secret of at least 32 bytes shared with the C1 client. |
| `GATEWAY_DB` | Defaults to `gateway.db` in the working directory. Protect the accompanying WAL and shared memory files too. |
| `GATEWAY_CONTROL_ADDR` | Defaults to `127.0.0.1:9091`. Only IPv4 loopback is accepted. |
| `GATEWAY_PROXY_ADDR` | Defaults to `127.0.0.1:9090`. For containers, bind to the dedicated private gateway interface and restrict network access to the sandboxes. |
| `GATEWAY_UPSTREAM_HOSTS` | Comma-separated exact HTTPS hostnames added to the built-in inference hosts. |
| `GATEWAY_ACP_WORKER_IMAGE` | Defaults to `yumibot-acp-worker:latest`. Set an empty value to disable subscription inference. The gateway checks Docker and the local image at startup. |
| `GATEWAY_ANTIGRAVITY_BIN` | CLI for interactive sign-in. Defaults to `antigravity` on PATH. |
| `GATEWAY_ACP_SLOT_VOLUME` | Compose sets this to its gateway database volume name. Leave unset on the host for an absolute slot bind mount. |
| `GATEWAY_<ENGINE>_TOKEN_URL`, `GATEWAY_<ENGINE>_CLIENT_ID` | Optional public-client settings for CLAUDE, CODEX or GROK. Configure both to refresh manually provisioned tokens. |

## C1

Send `Authorization: Bearer <control secret>` on every request. Success returns a JSON DTO or 204 for a mutation with no result. Keep the C1 secret on the server. Use a trusted admin backend for browser actions and exclude request bodies from logs. Use opaque account IDs such as UUIDs and keep names, IDs and base URLs free of secrets.

| Method and path | Body |
| --- | --- |
| POST /control/leases | LeaseRequest with a TTL of 1–3600 seconds. Issue parents first. |
| POST /control/leases/verify | `{"token":"…","required_scope":"gateway_proxy"}` |
| POST /control/leases/revoke-tree | `{"turn_id":"…"}` |
| PUT /control/quotas/{user_id} | UserQuota |
| GET or PUT /control/quotas/default | GET returns the current fallback. PUT replaces it with a UserQuota such as `{"daily_api_micros":20000000,"root_turn_api_micros":5000000,"requests_per_minute":60}`. |
| GET or PUT /control/network | PUT replaces `{"outbound_proxy":"","allowed_hosts":[]}`. GET adds `default_hosts` and masks any proxy password. |
| POST /control/oauth/start | Start a PKCE or device flow as described below. |
| POST /control/oauth/complete | Supply a flow ID and, for PKCE, the redirect or code and state. |
| POST /control/accounts/{id}/test | Empty body. Returns `{"ok":true,"status_code":200,"latency_ms":130,"message":"upstream reachable"}`. |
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

For a refreshable `oauth_subscription`, supply `access_token`, `refresh_token` and RFC 3339 `expires_at` in the credential object. An account with no working refresh adapter enters cooldown when renewal is needed.

### Network settings

PUT applies atomically to new requests, including token exchanges and refreshes. List exact hostnames without schemes, wildcards or paths. The built-in inference hosts are `api.anthropic.com`, `api.deepseek.com`, `api.openai.com`, `api.x.ai`, `cli-chat-proxy.grok.com`, `generativelanguage.googleapis.com`, `cloudcode-pa.googleapis.com` and `chatgpt.com`. The OAuth client also permits the built-in provider login hosts. Approve custom issuer hosts before starting a flow.

Use an empty proxy string for direct connections or an explicit `http://host:port`, `https://host:port` or `socks5://host:port`. Local operator proxies are permitted. Direct connections use checked public IPs. A configured proxy resolves approved hostnames remotely, so use a trusted proxy and restrict its access to private destinations. Proxy environment variables are ignored. The database encrypts the setting. Send the full proxy URL including credentials on replacement. Never submit the masked password from GET.

### Subscription onboarding

1. Create a pool. POST `{"pool_id":"primary","engine_family":"codex"}` to `/control/oauth/start`. Supported families are `claude`, `codex`, `grok`, `antigravity` and `dsh`. See the separate Antigravity and DeepSeek instructions below. Optional fields are `label`, `priority`, `mode`, `base_url`, `authorize_url`, `token_url`, `device_url`, `client_id`, `redirect_uri` and `scopes` (array or space-separated string). Explicit provider fields take precedence over `GATEWAY_<ENGINE>_<FIELD>` environment settings, then built-in defaults. The label appears as `metadata.label` on the saved account.
2. In the default `pkce` mode, open the returned `authorize_url` in the admin browser. Keep the returned `flow_id`, `state` and RFC 3339 `expires_at`. Paste the full redirect URL, even if the browser cannot load its loopback destination. POST `{"flow_id":"…","callback_url":"…"}` or `{"flow_id":"…","code":"…","state":"…"}` to `/control/oauth/complete`. The redirect must match the configured URI and contain a single code and state.
3. For `mode: "device"`, use a provider with an RFC 8628 device endpoint. Start returns `flow_id`, `mode`, `verification_uri`, `user_code`, `interval_seconds` and `expires_at`. Open the verification URI and enter the user code. POST `{"flow_id":"…"}` to complete. On HTTP 202 with `{"status":"pending","interval_seconds":5}`, wait the indicated interval before repeating.
4. Success returns `{"account_id":"…","engine_family":"codex","status":"healthy"}`. The gateway encrypts the tokens and renewal settings together. Flows expire after at most ten minutes. Restart the flow after expiry or a failed exchange.

The gateway implements public-client grants. Use a client, redirect and scopes authorized by the provider for your deployment. A provider may require separate registration or restrict a grant or subscription. The test endpoint performs a ten-second models probe without altering scheduling status. HTTP 200, 400, 404 and 405 show connectivity. HTTP 401 and 403 indicate authentication failure. A zero status means no upstream HTTP response was available.

### DeepSeek Harness

Start with `POST /control/oauth/start` and `{"pool_id":"primary","engine_family":"dsh"}`. Open the returned DeepSeek authorization URL. Paste the full `http://127.0.0.1:53682/oauth/callback` URL including its code and state into the admin UI, even if the browser reports a connection error. The C1 completion body is `{"flow_id":"…","callback_url":"…"}`. The gateway checks the callback against the pending PKCE flow. Login uses `platform.deepseek.com` exclusively for authentication. The encrypted account grant is bound to `https://api.deepseek.com` and has no refresh token. Sign in again after a grant expires.

For API key access, use the account example above with `engine_family` set to `dsh` and `base_url` set to `https://api.deepseek.com` or an approved compatible base URL. Use the base without the Anthropic messages path. Both discovery (`GET /control/models/dsh`, optionally with `?refresh=1`) and account tests send an authenticated `GET /models` relative to this base. DeepSeek probes require HTTP 200. Discovery filters models by Anthropic Messages support and the minimum DeepSeek Harness version.

On C3, send `POST /deepseek/anthropic/v1/messages` with the lease in `X-Api-Key` and `Anthropic-Version: 2023-06-01`. The gateway uses `X-DSH-Auth-Token` for account grants and `X-Api-Key` for API keys. HTTP 401 or provider code 40003 marks the account unhealthy. HTTP 402 and 429 trigger cooldown. The gateway tries another eligible account on explicit rejection before streaming begins.

### Antigravity subscriptions

Build the pinned Linux AMD64 worker from the repository root before starting gatewayd.

```sh
docker build -f docker/Dockerfile.acp-worker -t yumibot-acp-worker:latest .
ACP_TEST_IMAGE=yumibot-acp-worker:latest go test ./internal/gateway/acp -run TestDockerRelay
```

For a host deployment, run gatewayd as UID 1000 with a local Docker daemon and Antigravity CLI 1.6.4 installed for sign-in. The worker runs as UID 1000 and needs write access to the private slot. Compose builds both images, includes the CLI in gatewayd, and uses Docker volume subpaths to preserve the existing gateway UID 1001. Set `DOCKER_GID` to the socket group. Docker socket access gives gatewayd host-level privileges. Only deploy trusted gateway code and worker images. Each worker receives one slot and has no Docker socket, gateway database, or other account mounts.

1. Start a C1 flow with `{"pool_id":"primary","engine_family":"antigravity"}`. Open the returned URL and complete it with `{"flow_id":"…","code":"…"}`. Only the interactive login runs directly in gatewayd.
2. Protect the `antigravity/<account UUID>` directory next to the database like a credential. A healthy, ready slot outside cooldown makes Antigravity available through `GET /control/availability` when the worker is enabled. A healthy Gemini API key also enables the engine. The account test checks local readiness. Model discovery uses an isolated ACP session.
3. Send `POST /antigravity/v1/turns` on C3 with a scoped bearer lease and up to 4 MiB of JSON, for example `{"model":"gemini-4-neon","effort":"high","prompt":"Hello"}`. Model and effort are optional. SSE events carry `summary` or `answer` text followed by `done` on success. An `error` ends a failed stream. Summaries are limited to 16 KiB. The ledger records thought tokens with output tokens.

Discovery and turns serialize per slot. Each session pins a tool-free chat agent, declines permission requests, and cancels unexpected tool calls. Docker disables networking. A loopback adapter inside the worker carries authenticated CONNECT requests through a temporary Unix socket in the slot. This keeps the relay off the LAN and prevents direct egress even if a process ignores its proxy settings. Only the fixed Google inference and login hosts on port 443 are allowed. Gatewayd applies its current outbound proxy, including a local proxy such as `http://127.0.0.1:7890` when gatewayd runs on the host. In Compose, loopback belongs to the gateway container.

Subscription accounts take priority. A compatible Gemini API key at `https://generativelanguage.googleapis.com` can serve Gemini requests when no subscription is eligible or a provider rejects a turn for rate or quota before output. The API default is `gemini-2.5-flash`. An interrupted stream or unexpected worker failure ends the turn without replay.

## C3 and accounting

Use POST with a scoped turn lease in the bearer, X-Api-Key or X-Goog-Api-Key header. Supported paths cover DeepSeek messages, Anthropic messages and token counting, OpenAI and xAI responses and chat completions, and Gemini model generation, streaming and token counting. The pass-through request body limit is 16 MiB. Duplicate Idempotency-Key values in a turn return 409. Provider rejection retries share a model request ID and create separate attempts.

Users without an explicit quota inherit the reserved `_default` row, initially $20 per UTC day, $5 per root turn and 60 attempts per minute per user. Explicit quotas take precedence. A missing fallback or database error blocks reservations that need it. Zero means no allowance. The rolling minute counts attempts including failover. API spend is attributed to the UTC day of reservation and the entire root tree. A limit violation revokes that tree.

Set each API account's positive `reserve_micros` to a conservative per-call upper bound for all models available on that account. The example amount is illustrative. Enforce corresponding provider-side limits. The gateway cannot predict or undo a provider charge above the configured bound. If it observes an overrun it records the bill, revokes the tree and marks the account unhealthy.

For Anthropic Messages, input totals include ordinary input, cache reads and cache creation. Each cumulative counter is counted once. An SSE error fails the attempt and a stream ending without `message_stop` is interrupted. Neither is replayed once output begins.

Settlement uses provider `usage.cost_micros` when present, then complete token counts with both optional metadata prices `input_micros_per_million` and `output_micros_per_million`. Without usable billing, a successful or interrupted API stream consumes the reservation. Rejections release it. Unfinished holds survive crashes to avoid silently restoring potentially spent budget. Subscription calls consume no API budget.
