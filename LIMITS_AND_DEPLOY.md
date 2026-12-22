# ChatGPT No-Auth Proxy (OpenAI-compatible)

Text-only OpenAI-compatible proxy for anonymous `chatgpt.com` (`unauth-mweb`) chat. It creates a browser-style guest session, solves the upstream proof-of-work and Turnstile VM, obtains sentinel/conversation tokens, and exposes streaming and non-streaming chat endpoints. No ChatGPT account or cookies are required.

## Limits

### Proxy request and prompt limits

| Limit | Value | Notes |
|---|---|---|
| Listen port | `8072` (`PORT`) | Default |
| Request body | `8 MiB` | Enforced with `http.MaxBytesReader` |
| Flattened prompt | `110000` characters and `110000` UTF-8 bytes | Longer prompts are trimmed from the front with a truncation marker; the trailing `Assistant:` cue is preserved |
| History/message count | No separate cap | The `110000` prompt cap is the effective limit |
| Prompt fallback | `Hello` | Used when no usable prompt text is present |
| Upstream request timeout | `180s` (`UPSTREAM_TIMEOUT`) | Per request |
| Upstream retry-after | `60s` (`UPSTREAM_RETRY_AFTER`) | Cooldown hint after upstream `403`/`429` |
| Graceful drain | `30s` (`DRAIN_TIMEOUT`) | On shutdown |
| Client auth | optional `AUTH_KEY` | Empty means the API is open; otherwise send `Authorization: Bearer <AUTH_KEY>` |

Prompt handling:
- `system` and `developer` messages are merged into a `System instruction:` header; `SYSTEM_PROMPT` is used only when the request has no system/developer text.
- Conversation messages are flattened in order as `User: ...` / `Assistant: ...`; empty-role messages default to `User`.
- Message `content` may be a string or an array of text parts (`text`, `input_text`, or untyped parts). Non-text parts such as images are ignored.
- This is stateless: no conversation history is stored; clients must resend summary + recent messages each request.
- Internal upstream client retries transient sentinel errors up to 3 attempts, and retries a stale/unavailable conversation submission once if nothing has been streamed yet.

### Rate limits and scheduler defaults

| Env var | Default | Meaning |
|---|---:|---|
| `RATE_LIMIT_ENABLED` | `true` | Set `false` to disable limiter/queue/circuit |
| `RPM_LIMIT` | `30` | Global requests/minute |
| `USER_RPM_LIMIT` | `10` | Per-user requests/minute |
| `USER_RPM_BURST` | `3` | Per-user token bucket burst |
| `MAX_CONCURRENCY` | `4` | Global simultaneous upstream requests |
| `USER_MAX_CONCURRENCY` | `2` | Per-user simultaneous upstream requests |
| `MAX_QUEUE` | `64` | Global waiting queue length |
| `USER_MAX_QUEUED` | `8` | Per-user waiting queue length |
| `QUEUE_TIMEOUT` | `180s` | Max queue wait before `429` |
| `CIRCUIT_FAIL_THRESHOLD` | `3` | Consecutive upstream failures before circuit opens |
| `CIRCUIT_COOLDOWN` | `60s` | Circuit open cooldown |
| `REQUIRE_CLIENT_ID` | `false` | Require a valid `X-Client-Id` when `true` |

Per-user identity: `X-Client-Id` first, then the first `X-Forwarded-For` address, then the remote IP. Give each client a stable `X-Client-Id` for fair sharing.

Error mapping:
- Busy scheduler/queue full/queue timeout/cooldown: `429` with `Retry-After` when available.
- Circuit open: `503` (`circuit_open`).
- Upstream `400` and `429` pass through (`429` gets `Retry-After: 60`).
- Upstream auth/challenge failures map to `502`; timeouts map to `504`.
- During streaming, errors are sent as an SSE `data:` error object followed by `data: [DONE]`.

### Endpoints and models

| Method | Path | Auth |
|---|---|---|
| `POST` | `/v1/chat/completions` | If `AUTH_KEY` is set |
| `GET` | `/v1/models`, `/models`, `/v1/models/{id}`, `/models/{id}` | If `AUTH_KEY` is set |
| `GET` | `/health`, `/healthz` | No |

Models: `auto` (default), `gpt-4o`, `gpt-4o-mini`, `gpt-4.1-mini`; aliases `gpt-5` → `auto`, `o3` → `auto`. The anonymous upstream uses its guest default model; model names are validated and echoed in responses but do not select a different upstream model. Unknown models return `400 unsupported_model`.

## Limitations

- **Unofficial guest upstream**: depends on observed anonymous `chatgpt.com` web endpoints, proof-of-work, Turnstile VM, and sentinel tokens. OpenAI can change or block this at any time; no SLA and protocol updates may be required.
- **Guest behavior only**: responses come from the guest default persona/model; `gpt-4o`/`gpt-4.1-mini` etc. are compatibility names, not real model routing. Service quality and limits are controlled by OpenAI's guest tier.
- **Text only**: no image generation, no native tool/function calling, no agent mode, no embeddings.
- **Prompt loss on very long conversations**: anything beyond `110000` chars/bytes is truncated (earlier messages dropped with a marker), except the system header is preserved as far as possible. Clients should summarize long roleplay history.
- **Single shared anonymous session**: all users share the proxy's upstream guest session and rate limit. Upstream throttling or a challenge affects everyone; there is no per-user upstream isolation.
- **In-memory scheduler**: rate limits, queue, and circuit state live in the process; run one replica. State resets on restart and is not shared across instances.
- **Auth optional**: `AUTH_KEY` is empty by default, leaving the API open. Always set a strong key before public deployment. `/health` is unauthenticated and exposes scheduler stats (queue depth, active slots, user count, circuit state).
- **No persistence or usage data**: no conversation storage, no token usage accounting, no analytics; memory-only queue.
- **No client-side retry/backoff**: aside from the internal transient retries above, clients must honor `429`/`Retry-After` themselves.
- **Anonymous guest compliance**: use only within the upstream's terms; no privacy guarantee for data sent through a third-party anonymous endpoint.
- **Concurrency risk**: default `MAX_CONCURRENCY=4` can stress `chatgpt.com` and trigger blocks; lower it to `1`–`2` for ~3 roleplay users if you see challenges or `429`s.

## Deploy Guide

### 1. Build and test

```powershell
cd chatgpt-noauth
go test -count=1 ./...
go build -ldflags="-s -w" -trimpath -o chatgpt-noauth-proxy.exe .
```

Run locally:

```powershell
Copy-Item .env.example .env
# edit .env: set AUTH_KEY, optional SYSTEM_PROMPT, tune limits
go run .
```

The server listens on `http://localhost:8072` (`/v1` base). Example:

```powershell
curl.exe http://localhost:8072/v1/chat/completions `
  -H "Authorization: Bearer replace_with_a_long_random_api_key" `
  -H "X-Client-Id: user-1" `
  -H "Content-Type: application/json" `
  -d '{"model":"auto","stream":true,"messages":[{"role":"system","content":"You are a roleplay narrator."},{"role":"user","content":"Start the story."}]}'
```

### 2. Environment variables

```env
PORT=8072
AUTH_KEY=<long random secret>
ALLOWED_ORIGIN=*
SYSTEM_PROMPT=
RATE_LIMIT_ENABLED=true
RPM_LIMIT=30
USER_RPM_LIMIT=10
USER_RPM_BURST=3
MAX_CONCURRENCY=4
USER_MAX_CONCURRENCY=2
MAX_QUEUE=64
USER_MAX_QUEUED=8
QUEUE_TIMEOUT=180s
REQUIRE_CLIENT_ID=false
CIRCUIT_FAIL_THRESHOLD=3
CIRCUIT_COOLDOWN=60s
UPSTREAM_RETRY_AFTER=60s
UPSTREAM_TIMEOUT=180s
DRAIN_TIMEOUT=30s
```

For ~3 roleplay users, consider lowering `RPM_LIMIT` to `18`–`24`, `USER_RPM_LIMIT` to `6`, `USER_RPM_BURST` to `1`, `MAX_CONCURRENCY` to `1`–`2`, `MAX_QUEUE` to `9`, `USER_MAX_QUEUED` to `2`, and `QUEUE_TIMEOUT` to `60s` to reduce upstream challenge risk.

### 3. Docker / Compose

The repo includes a `Dockerfile` and `docker-compose.yml` (binds `127.0.0.1:8072:8072` and reads `.env`):

```powershell
Copy-Item .env.example .env
# edit .env
docker compose up --build -d
```

or manually:

```powershell
docker build -t chatgpt-noauth-proxy .
docker run -d --name chatgpt-noauth-proxy --restart unless-stopped `
  -p 127.0.0.1:8072:8072 --env-file .env chatgpt-noauth-proxy
```

### 4. VPS with systemd / Caddy / nginx

`deploy/` contains ready-to-adapt files:
- `deploy/chatgpt-noauth-proxy.service` — systemd unit (user `chatgpt-noauth`, WorkingDirectory `/opt/chatgpt-noauth-proxy`, env `/etc/chatgpt-noauth-proxy.env`).
- `deploy/Caddyfile` — reverse proxy on port `8072`, SSE flushing enabled (`flush_interval -1`), 8MB request body cap, 660s write timeout.
- `deploy/nginx.conf` — reverse proxy with `proxy_buffering off`, `client_max_body_size 8m`, and 660s read/send timeouts.

Typical setup:

```bash
sudo useradd --system --no-create-home --shell /usr/sbin/nologin chatgpt-noauth
sudo mkdir -p /opt/chatgpt-noauth-proxy
sudo cp chatgpt-noauth-proxy /opt/chatgpt-noauth-proxy/
sudo cp deploy/chatgpt-noauth-proxy.service /etc/systemd/system/
sudo install -m 600 .env /etc/chatgpt-noauth-proxy.env
sudo systemctl daemon-reload && sudo systemctl enable --now chatgpt-noauth-proxy
```

Terminate HTTPS at Caddy/nginx (pass `AUTH_KEY` in headers only over TLS). Health check: unauthenticated `GET /health`. Keep exactly one instance behind the proxy so the in-memory scheduler/queue/circuit stay consistent.

Wasmer/edge/serverless is not recommended: Go `wasip1` lacks outbound socket support, SSE needs long-lived streams, and per-process rate limiting/queue state fragments across scaled instances. Prefer a single VPS/container, Render, or single-instance Cloud Run.
