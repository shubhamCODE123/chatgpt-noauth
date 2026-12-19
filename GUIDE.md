# Guide and Limits

This guide covers setup, API usage, operational limits, and security expectations for the ChatGPT No-Auth Text Proxy.

## 1. What This Service Does

The proxy exposes an OpenAI-compatible chat API backed by anonymous `chatgpt.com` web chat. It handles the guest browser session, proof-of-work, Turnstile VM, sentinel finalize, and conversation streaming internally.

Use it only for text chat. It does not provide account features, conversation history, image generation, tools/function calling, or agent mode.

## 2. Requirements

- Go `1.26.5` or newer, or Docker with Compose
- Outbound HTTPS access to `chatgpt.com`
- No ChatGPT cookies, account, or API key are required
- A client API key is strongly recommended before public exposure

## 3. Setup

### Local

```powershell
cd chatgpt-noauth
Copy-Item .env.example .env
# Edit .env and set an unguessable AUTH_KEY
go run .
```

The service listens on `http://localhost:8072` by default.

### Docker

```powershell
cd chatgpt-noauth
Copy-Item .env.example .env
# Edit .env and set an unguessable AUTH_KEY
docker compose up --build -d
```

Check readiness:

```bash
curl http://localhost:8072/health
```

## 4. API Usage

### Authentication

If `AUTH_KEY` is set, send it on every API request:

```http
Authorization: Bearer <AUTH_KEY>
```

`/health` and `/healthz` never require authentication. If `AUTH_KEY` is empty, the API is open; only do this on a trusted local network.

### List models

```bash
curl http://localhost:8072/v1/models \
  -H "Authorization: Bearer <AUTH_KEY>"
```

### Non-streaming chat

```bash
curl -X POST http://localhost:8072/v1/chat/completions \
  -H "Authorization: Bearer <AUTH_KEY>" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "auto",
    "stream": false,
    "messages": [
      {"role": "system", "content": "Be concise."},
      {"role": "user", "content": "Reply with exactly: pong"}
    ]
  }'
```

### Streaming chat

```bash
curl -N -X POST http://localhost:8072/v1/chat/completions \
  -H "Authorization: Bearer <AUTH_KEY>" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-4o",
    "stream": true,
    "messages": [{"role": "user", "content": "Explain queues simply."}]
  }'
```

Streaming responses use SSE and finish with `data: [DONE]`. Errors after streaming starts are sent as an SSE error object followed by `[DONE]`.

### Models

| Model | Behavior |
|---|---|
| `auto` | Default guest model |
| `gpt-4o` | Compatibility name; uses the guest default upstream |
| `gpt-4o-mini` | Compatibility name; uses the guest default upstream |
| `gpt-4.1-mini` | Compatibility name; uses the guest default upstream |
| `gpt-5` | Alias for `auto` |
| `o3` | Alias for `auto` |

Model names are validated and echoed in responses. The anonymous upstream does not switch models based on these names.

### Prompt behavior

- `system` and `developer` messages are merged into a `System instruction:` header.
- Other messages become `User:` / `Assistant:` transcript lines in request order.
- String content and text parts (`text`, `input_text`, or untyped parts) are accepted.
- Image and other non-text parts are ignored.
- An empty request falls back to `Hello`.
- `SYSTEM_PROMPT` is used only when the request has no system/developer text.
- Prompts are capped at `110000` characters and `110000` UTF-8 bytes; the trailing `Assistant:` cue is preserved.

## 5. Limits

### Request and prompt limits

| Limit | Default | Notes |
|---|---:|---|
| HTTP request body | 8 MiB | Larger requests are rejected |
| Prompt length | 110,000 characters | Excess text is truncated |
| Prompt size | 110,000 UTF-8 bytes | Excess bytes are truncated |
| Upstream request timeout | 180s | `UPSTREAM_TIMEOUT` |
| Queue wait timeout | 180s | `QUEUE_TIMEOUT` |
| Graceful shutdown drain | 30s | `DRAIN_TIMEOUT` |

### Rate and concurrency defaults

| Setting | Default |
|---|---:|
| Global requests per minute (`RPM_LIMIT`) | 30 |
| Per-user requests per minute (`USER_RPM_LIMIT`) | 10 |
| Per-user burst (`USER_RPM_BURST`) | 3 |
| Global concurrent requests (`MAX_CONCURRENCY`) | 4 |
| Per-user concurrent requests (`USER_MAX_CONCURRENCY`) | 2 |
| Global queue size (`MAX_QUEUE`) | 64 |
| Per-user queue size (`USER_MAX_QUEUED`) | 8 |
| Circuit failure threshold (`CIRCUIT_FAIL_THRESHOLD`) | 3 |
| Circuit cooldown (`CIRCUIT_COOLDOWN`) | 60s |

Per-user identity comes from `X-Client-Id`, then the first `X-Forwarded-For` address, then the remote IP. Set `RATE_LIMIT_ENABLED=false` only when upstream capacity and access are fully controlled.

### Functional limits

- Text chat only; no image generation, tools, function calling, or agent mode.
- No ChatGPT account, cookies, or persistent conversation history.
- Guest upstream responses may be shorter, rate-limited, or unavailable during rollouts.
- The upstream protocol can change without notice and may require proxy updates.
- Streaming requires proxies and clients to disable response buffering.
- There is no built-in TLS termination; use Caddy, nginx, or another reverse proxy.

## 6. Error Handling

| Status | Meaning |
|---|---|
| `400` | Invalid JSON, unsupported model, or upstream bad request |
| `401` | Missing or invalid `AUTH_KEY` |
| `429` | Rate limit, queue full, or upstream rate limit |
| `502` | Upstream challenge/session/auth failure |
| `504` | Upstream timeout |

For `429`, clients should honor `Retry-After` when present and back off exponentially.

## 7. Security and Public Repository Rules

- Never commit `.env`, cookies, API keys, access tokens, session identifiers, logs containing user data, or generated binaries.
- Keep only placeholder values in `.env.example`.
- Set an unguessable `AUTH_KEY` before exposing the service.
- Terminate TLS at a trusted reverse proxy and avoid exposing the Go port directly to the internet.
- Bind Docker publishing to `127.0.0.1` unless a trusted reverse proxy handles access control.
- Rotate `AUTH_KEY` if it is leaked.
- Do not log prompts, responses, or authentication headers.
- Follow the upstream service's terms and applicable laws; do not use the proxy for abuse, spam, or bypassing access controls.

## 8. Deployment Notes

Example files are provided in `deploy/`:

- `Caddyfile`
- `nginx.conf`
- `chatgpt-noauth-proxy.service`

For SSE, disable proxy buffering and allow long read/write timeouts. The provided Caddy and nginx examples use port `8072` and disable buffering.

## 9. Verification

Run the unit suite:

```powershell
go test ./...
```

Check formatting and static analysis:

```powershell
gofmt -w .
go vet ./...
```

Live smoke test:

```bash
curl http://localhost:8072/health
```

A healthy response is `200` with JSON containing `"status":"ok"`. Live chat success depends on anonymous access to `chatgpt.com` remaining available from your network.
