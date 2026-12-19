package main

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

var (
	sched *scheduler

	upstreamRetryAfterDelay time.Duration
	upstreamTimeout         = 180 * time.Second
	drainTimeout            = 30 * time.Second
)

func envInt(key string, def int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		log.Printf("WARNING: invalid %s=%q, using default %d", key, raw, def)
		return def
	}
	return n
}

func envBool(key string, def bool) bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	switch raw {
	case "":
		return def
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		log.Printf("WARNING: invalid %s=%q, using default %t", key, raw, def)
		return def
	}
}

func envDuration(key string, def time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
		return d
	}
	if secs, err := strconv.Atoi(raw); err == nil && secs >= 0 {
		return time.Duration(secs) * time.Second
	}
	log.Printf("WARNING: invalid %s=%q, using default %s", key, raw, def)
	return def
}

func initRateLimit() {
	upstreamRetryAfterDelay = envDuration("UPSTREAM_RETRY_AFTER", 60*time.Second)
	upstreamTimeout = envDuration("UPSTREAM_TIMEOUT", 180*time.Second)
	drainTimeout = envDuration("DRAIN_TIMEOUT", 30*time.Second)
	if !envBool("RATE_LIMIT_ENABLED", true) {
		log.Println("Rate limiting disabled (RATE_LIMIT_ENABLED=false)")
		return
	}

	cfg := schedulerConfig{
		rpmLimit:             envInt("RPM_LIMIT", 30),
		userRpmLimit:         envInt("USER_RPM_LIMIT", 10),
		userRpmBurst:         envInt("USER_RPM_BURST", 3),
		maxConcurrency:       envInt("MAX_CONCURRENCY", 4),
		userMaxConcurrency:   envInt("USER_MAX_CONCURRENCY", 2),
		maxQueue:             envInt("MAX_QUEUE", 64),
		userMaxQueued:        envInt("USER_MAX_QUEUED", 8),
		queueTimeout:         envDuration("QUEUE_TIMEOUT", 180*time.Second),
		circuitFailThreshold: envInt("CIRCUIT_FAIL_THRESHOLD", 3),
		circuitCooldown:      envDuration("CIRCUIT_COOLDOWN", 60*time.Second),
		requireClientID:      envBool("REQUIRE_CLIENT_ID", false),
		upstreamTimeout:      upstreamTimeout,
		drainTimeout:         drainTimeout,
	}

	if cfg.maxConcurrency == 0 {
		log.Println("WARNING: MAX_CONCURRENCY=0 means unlimited concurrency; chatgpt.com may throttle or block the request")
	}
	if cfg.maxQueue == 0 {
		log.Println("WARNING: MAX_QUEUE=0 means no queueing; excess requests get an immediate 429")
	}

	sched = newScheduler(cfg)
	sched.Start()
	log.Printf("Rate limit: rpm=%d user_rpm=%d/%d max_conc=%d/%d queue=%d/%d timeout=%s circuit=%d/%s",
		cfg.rpmLimit, cfg.userRpmLimit, cfg.userRpmBurst, cfg.maxConcurrency, cfg.userMaxConcurrency,
		cfg.maxQueue, cfg.userMaxQueued, cfg.queueTimeout, cfg.circuitFailThreshold, cfg.circuitCooldown)
}

func stopRateLimit() {
	if sched != nil {
		sched.Stop()
	}
}

func clientIdentifier(r *http.Request) string {
	if id := strings.TrimSpace(r.Header.Get("X-Client-Id")); id != "" {
		return id
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if first := strings.TrimSpace(strings.Split(xff, ",")[0]); first != "" {
			return first
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

func acquireRequestSlot(w http.ResponseWriter, r *http.Request) (func(), bool) {
	if sched == nil {
		return func() {}, true
	}
	release, err := sched.Acquire(r.Context(), clientIdentifier(r))
	if err == nil {
		return release, true
	}
	if err == ErrCancelled {
		return nil, false
	}

	status := http.StatusTooManyRequests
	errType := "rate_limit_error"
	code := "rate_limit_exceeded"
	switch err {
	case ErrShuttingDown:
		status = http.StatusServiceUnavailable
		errType = "server_error"
		code = "shutting_down"
	case ErrCircuitOpen:
		status = http.StatusServiceUnavailable
		errType = "server_error"
		code = "circuit_open"
	case ErrInvalidClientID:
		status = http.StatusBadRequest
		errType = "invalid_request_error"
		code = "invalid_client_id"
	}
	switch err {
	case ErrCooldown:
		if remaining := sched.CooldownRemaining(); remaining > 0 {
			w.Header().Set("Retry-After", fmt.Sprintf("%d", int(remaining.Seconds())+1))
		}
	case ErrQueueFull, ErrUserQueueFull, ErrTimeout:
		w.Header().Set("Retry-After", "60")
	}
	sendError(w, err.Error(), errType, code, status)
	return nil, false
}

func recordUpstreamResult(status int) {
	if sched == nil {
		return
	}
	if status == 0 {
		status = http.StatusBadGateway
	}
	if status >= 200 && status < 300 {
		sched.RecordSuccess()
		return
	}
	var retryAfter time.Duration
	if status == http.StatusForbidden || status == http.StatusTooManyRequests {
		retryAfter = upstreamRetryAfterDelay
	}
	sched.RecordFailure(status, retryAfter)
}
