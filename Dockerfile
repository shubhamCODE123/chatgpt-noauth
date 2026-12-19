FROM golang:1.26-alpine AS build

WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -trimpath -o /out/chatgpt-noauth-proxy .

FROM alpine:3.22

RUN apk add --no-cache ca-certificates && addgroup -S app && adduser -S app -G app

WORKDIR /app
COPY --from=build /out/chatgpt-noauth-proxy /app/chatgpt-noauth-proxy

USER app
EXPOSE 8072

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD wget -qO- "http://127.0.0.1:${PORT:-8072}/health" || exit 1

ENTRYPOINT ["/app/chatgpt-noauth-proxy"]
