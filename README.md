# ChatGPT No-Auth Text Proxy

OpenAI-compatible, text-only Go proxy for anonymous `chatgpt.com` (`unauth-mweb`) chat. It creates the browser-style session, solves the upstream proof-of-work and Turnstile VM, obtains sentinel/conversation tokens, and exposes streaming and non-streaming chat endpoints. No ChatGPT cookies or accounts are required.

## Features

- OpenAI-compatible `POST /v1/chat/completions` with SSE streaming and non-stream JSON responses
- Pure-Go browser profile, proof-of-work solver, and Turnstile VM (no Node/Python/browser dependency)
- Text-only prompt flattening for system, developer, user, and assistant messages
- Optional `AUTH_KEY`, CORS, per-user rate limiting, concurrency queue, and circuit breaker
- `GET /v1/models`, `GET /health`, and `GET /healthz`

## Endpoints

| Method | Path | Auth | Description |
|---|---|---|---|
| POST | `/v1/chat/completions` | If `AUTH_KEY` is set | Chat completion, stream or non-stream |
| GET | `/v1/models` or `/models` | If `AUTH_KEY` is set | List supported models |
| GET | `/v1/models/{id}` or `/models/{id}` | If `AUTH_KEY` is set | Get one model |
| GET | `/health` or `/healthz` | No | Health and scheduler statistics |

When `AUTH_KEY` is empty, no authentication is required. Otherwise send `Authorization: Bearer <AUTH_KEY>`.

## Models

| Model | Notes |
|---|---|
| `auto` | Default guest ChatGPT model |
| `gpt-4o` | Compatibility model name |
| `gpt-4o-mini` | Compatibility model name |
| `gpt-4.1-mini` | Compatibility model name |
| `gpt-5` | Alias for `auto` (echoed in responses) |
| `o3` | Alias for `auto` (echoed in responses) |

The anonymous upstream uses its guest default model; model names are validated and echoed in OpenAI responses but do not select a different upstream model.

## Prompt Handling

- `system` and `developer` messages are combined into a `System instruction:` header.
- Conversation messages are labelled as `User:` or `Assistant:` in request order.
- Message content may be a string or an array of text parts (`text`, `input_text`, or parts without a type). Non-text parts such as images are ignored.
- Requests with no usable prompt fall back to `Hello`.
- `SYSTEM_PROMPT`, when set, is used only if the request contains no system/developer text.
- Flattened prompts are capped at `110000` characters and `110000` UTF-8 bytes with a truncation marker; the trailing `Assistant:` cue is preserved.

## Quick Start

```powershell
cd chatgpt-noauth
Copy-Item .env.example .env
# Set AUTH_KEY if you want to require a client key
go run .
```

The server listens on port `8072` by default.

With Docker:

```powershell
Copy-Item .env.example .env
docker compose up --build -d
```

## Usage

Non-streaming:

```bash
curl -X POST http://localhost:8072/v1/chat/completions \
  -H "Authorization: Bearer replace_with_a_long_random_api_key" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "auto",
    "stream": false,
    "messages": [{"role": "user", "content": "Reply with exactly: pong"}]
  }'
```

Streaming:

```bash
curl -N -X POST http://localhost:8072/v1/chat/completions \
  -H "Authorization: Bearer replace_with_a_long_random_api_key" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gpt-4o",
    "stream": true,
    "messages": [{"role": "user", "content": "Explain queues in simple terms."}]
  }'
```

List models:

```bash
curl http://localhost:8072/v1/models \
  -H "Authorization: Bearer replace_with_a_long_random_api_key"
```

## Environment Variables

| Variable | Default | Description |
|---|---|---|
| `AUTH_KEY` | empty | Client API key via `Authorization: Bearer <key>`; empty means open |
| `ALLOWED_ORIGIN` | `*` | CORS `Access-Control-Allow-Origin` value |
| `PORT` | `8072` | Listen port |
| `SYSTEM_PROMPT` | empty | Default system instruction when the request has no system/developer text |
| `RATE_LIMIT_ENABLED` | `true` | Set `false` to disable rate limiting, queueing, and circuit breaker |
| `RPM_LIMIT` | `30` | Global requests per minute |
| `USER_RPM_LIMIT` | `10` | Per-user requests per minute |
| `USER_RPM_BURST` | `3` | Per-user token-bucket burst |
| `MAX_CONCURRENCY` | `4` | Global concurrent upstream requests; `0` means unlimited |
| `USER_MAX_CONCURRENCY` | `2` | Per-user concurrent upstream requests |
| `MAX_QUEUE` | `64` | Global queue size; `0` rejects excess requests immediately |
| `USER_MAX_QUEUED` | `8` | Per-user queue size |
| `QUEUE_TIMEOUT` | `180s` | Maximum time to wait for a slot |
| `REQUIRE_CLIENT_ID` | `false` | Require `X-Client-Id` for identifying clients |
| `CIRCUIT_FAIL_THRESHOLD` | `3` | Consecutive upstream failures before opening circuit |
| `CIRCUIT_COOLDOWN` | `60s` | Circuit open duration |
| `UPSTREAM_RETRY_AFTER` | `60s` | Cooldown after upstream 403/429 |
| `UPSTREAM_TIMEOUT` | `180s` | Maximum duration for one upstream request |
| `DRAIN_TIMEOUT` | `30s` | Graceful shutdown drain timeout |

Per-user limits use `X-Client-Id` first, then the first `X-Forwarded-For` address, then the remote IP. Give each client a stable `X-Client-Id` for fair sharing.

Duration values accept Go durations such as `90s` or `2m`, or a plain number of seconds. Integer and boolean variables are validated at startup; invalid values log a warning and use the default.

## Error Responses

Errors use the OpenAI format:

```json
{
  "error": {
    "message": "Unsupported model",
    "type": "invalid_request_error",
    "param": null,
    "code": "unsupported_model"
  }
}
```

Streaming errors are sent as an SSE `data:` error object followed by `data: [DONE]`. Upstream 400 and 429 statuses are passed through; upstream authentication/challenge failures map to `502`, timeouts to `504`, and busy schedulers to `429`.

## Limitations

- Text chat only: no image generation, tools/function calling, or agent mode.
- Anonymous guest chat is subject to upstream rate limits and model rollouts; responses come from the guest default persona.
- The proxy depends on currently observed `chatgpt.com` anonymous web endpoints and may need protocol updates if upstream changes them.
- No account cookies or conversation-history persistence are used.

## Testing

```powershell
go test ./...
```

The suite covers prompt flattening and caps, NDJSON/source parsing, model routing, auth and HTTP validation, proof-of-work, sentinel parsing, Turnstile token validation, and Turnstile VM null/undefined/matching behavior. Live upstream behavior depends on chatgpt.com reachability.

## Deployment

Example `deploy/` files are included for Caddy, nginx, and systemd on port `8072`. Set an unguessable `AUTH_KEY` before exposing the service publicly. Caddy/nginx configurations disable response buffering for SSE streaming.
