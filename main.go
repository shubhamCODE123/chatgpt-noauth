package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

var (
	port          = envOrDefault("PORT", "8072")
	authKey       = strings.TrimSpace(os.Getenv("AUTH_KEY"))
	allowedOrigin = envOrDefault("ALLOWED_ORIGIN", "*")
	systemPrompt  = os.Getenv("SYSTEM_PROMPT")
)

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

type chatRequest struct {
	Messages []chatMessage `json:"messages"`
	Model    string        `json:"model"`
	Stream   bool          `json:"stream"`
}

type chatMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type openAIChunk struct {
	ID      string         `json:"id"`
	Object  string         `json:"object"`
	Created int64          `json:"created"`
	Model   string         `json:"model"`
	Choices []openAIChoice `json:"choices"`
}

type openAIChoice struct {
	Index        int     `json:"index"`
	Delta        delta   `json:"delta"`
	FinishReason *string `json:"finish_reason"`
}

type delta struct {
	Content string `json:"content,omitempty"`
	Role    string `json:"role,omitempty"`
}

type openAIModel struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
	Name    string `json:"name,omitempty"`
}

type modelDef struct {
	id      string
	name    string
	aliases []string
}

var exposedModels = []modelDef{
	{id: "auto", name: "ChatGPT (guest default)"},
	{id: "gpt-4o", name: "GPT-4o"},
	{id: "gpt-4o-mini", name: "GPT-4o mini"},
	{id: "gpt-4.1-mini", name: "GPT-4.1 mini"},
}

var modelAliasMap = map[string]string{
	"gpt-5": "auto",
	"o3":    "auto",
}

func resolveModel(model string) (canonical, responseModel string, ok bool) {
	model = strings.TrimSpace(model)
	if model == "" {
		return "auto", "auto", true
	}
	for _, m := range exposedModels {
		if m.id == model {
			return m.id, m.id, true
		}
	}
	if canonical, exists := modelAliasMap[model]; exists {
		return canonical, model, true
	}
	return "", "", false
}

func generateID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func newUUID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%08x-%04x-4%03x-8%03x-%012x", time.Now().UnixNano()&0xffffffff, time.Now().UnixNano()&0xffff, time.Now().UnixNano()&0xfff, time.Now().UnixNano()&0xfff, time.Now().UnixNano()&0xffffffffffff)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func sendJSON(w http.ResponseWriter, data any, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func sendError(w http.ResponseWriter, message, errType string, code any, status int) {
	sendJSON(w, map[string]any{
		"error": map[string]any{
			"message": message,
			"type":    errType,
			"param":   nil,
			"code":    code,
		},
	}, status)
}

func isAuthenticated(r *http.Request) bool {
	if authKey == "" {
		return true
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if auth == authKey {
		return true
	}
	if len(auth) > 7 && strings.EqualFold(auth[:7], "bearer ") {
		return strings.TrimSpace(auth[7:]) == authKey
	}
	return false
}

func publicStatusForError(err error) int {
	if err == nil {
		return http.StatusOK
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout
	}
	if st := upstreamStatusOf(err); st > 0 {
		switch st {
		case http.StatusTooManyRequests:
			return http.StatusTooManyRequests
		case http.StatusBadRequest:
			return http.StatusBadRequest
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict:
			return http.StatusBadGateway
		default:
			if st >= 400 && st <= 599 {
				return st
			}
		}
	}
	return http.StatusBadGateway
}

func errorCodeForStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "upstream_bad_request"
	case http.StatusTooManyRequests:
		return "upstream_rate_limited"
	case http.StatusGatewayTimeout:
		return "upstream_timeout"
	default:
		return "upstream_error"
	}
}

func errorTypeForStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid_request_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	default:
		return "upstream_error"
	}
}

func handleModels(w http.ResponseWriter, r *http.Request) {
	now := time.Now().Unix()
	path := r.URL.Path
	rest := ""
	if strings.HasPrefix(path, "/v1/models") {
		rest = strings.TrimPrefix(path, "/v1/models")
	} else {
		rest = strings.TrimPrefix(path, "/models")
	}
	rest = strings.Trim(rest, "/")
	if rest != "" {
		_, responseModel, ok := resolveModel(rest)
		if !ok {
			sendError(w, "Model not found", "invalid_request_error", "model_not_found", http.StatusNotFound)
			return
		}
		sendJSON(w, openAIModel{
			ID:      responseModel,
			Object:  "model",
			Created: now,
			OwnedBy: "openai",
			Name:    responseModel,
		}, http.StatusOK)
		return
	}
	data := make([]openAIModel, 0, len(exposedModels))
	for _, m := range exposedModels {
		data = append(data, openAIModel{
			ID:      m.id,
			Object:  "model",
			Created: now,
			OwnedBy: "openai",
			Name:    m.name,
		})
	}
	sendJSON(w, map[string]any{
		"object": "list",
		"data":   data,
	}, http.StatusOK)
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	status := map[string]any{"status": "ok"}
	if sched != nil {
		qd, active, users, circuit := sched.Stats()
		status["queue_depth"] = qd
		status["active_slots"] = active
		status["user_count"] = users
		status["circuit_state"] = circuit
	}
	sendJSON(w, status, http.StatusOK)
}

func handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	var body chatRequest
	r.Body = http.MaxBytesReader(w, r.Body, 8<<20)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		sendError(w, "Invalid JSON request body", "invalid_request_error", "invalid_json", http.StatusBadRequest)
		return
	}
	_, responseModel, ok := resolveModel(body.Model)
	if !ok {
		sendError(w, "Unsupported model", "invalid_request_error", "unsupported_model", http.StatusBadRequest)
		return
	}
	prompt := flattenMessages(body.Messages, systemPrompt)

	release, ok := acquireRequestSlot(w, r)
	if !ok {
		return
	}
	defer release()

	if !body.Stream {
		content, err := doChat(r.Context(), prompt, nil)
		if err != nil {
			status := publicStatusForError(err)
			recordUpstreamResult(status)
			if status == http.StatusTooManyRequests {
				w.Header().Set("Retry-After", "60")
			}
			sendError(w, err.Error(), errorTypeForStatus(status), errorCodeForStatus(status), status)
			return
		}
		recordUpstreamResult(http.StatusOK)
		sendJSON(w, map[string]any{
			"id":      "chatcmpl-" + generateID(),
			"object":  "chat.completion",
			"created": time.Now().Unix(),
			"model":   responseModel,
			"choices": []map[string]any{
				{
					"index": 0,
					"message": map[string]any{
						"role":    "assistant",
						"content": content,
					},
					"finish_reason": "stop",
				},
			},
		}, http.StatusOK)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	writeSSE := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		_, _ = w.Write([]byte("data: "))
		_, _ = w.Write(b)
		_, _ = w.Write([]byte("\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}
	cid := "chatcmpl-" + generateID()
	created := time.Now().Unix()
	writeSSE(openAIChunk{
		ID:      cid,
		Object:  "chat.completion.chunk",
		Created: created,
		Model:   responseModel,
		Choices: []openAIChoice{{Index: 0, Delta: delta{Role: "assistant"}}},
	})
	emitDelta := func(text string) {
		writeSSE(openAIChunk{
			ID:      cid,
			Object:  "chat.completion.chunk",
			Created: time.Now().Unix(),
			Model:   responseModel,
			Choices: []openAIChoice{{Index: 0, Delta: delta{Content: text}}},
		})
	}

	_, err := doChat(r.Context(), prompt, emitDelta)
	if err != nil {
		if r.Context().Err() != nil && errors.Is(r.Context().Err(), context.Canceled) {
			return
		}
		status := publicStatusForError(err)
		recordUpstreamResult(status)
		writeSSE(map[string]any{
			"error": map[string]any{
				"message": err.Error(),
				"type":    errorTypeForStatus(status),
				"code":    errorCodeForStatus(status),
			},
		})
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		return
	}
	recordUpstreamResult(http.StatusOK)
	finish := "stop"
	writeSSE(openAIChunk{
		ID:      cid,
		Object:  "chat.completion.chunk",
		Created: time.Now().Unix(),
		Model:   responseModel,
		Choices: []openAIChoice{{Index: 0, Delta: delta{}, FinishReason: &finish}},
	})
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	if flusher != nil {
		flusher.Flush()
	}
}

func withMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", allowedOrigin)
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Client-Id")
		if allowedOrigin != "*" {
			w.Header().Add("Vary", "Origin")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodGet && (r.URL.Path == "/" || r.URL.Path == "/health" || r.URL.Path == "/healthz") {
			next(w, r)
			return
		}
		if !isAuthenticated(r) {
			sendError(w, "Invalid or missing authentication token", "authentication_error", "invalid_api_key", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func router(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch {
	case path == "/v1/chat/completions" && r.Method == http.MethodPost:
		handleChatCompletions(w, r)
	case (path == "/v1/models" || path == "/models" || strings.HasPrefix(path, "/v1/models/") || strings.HasPrefix(path, "/models/")) && r.Method == http.MethodGet:
		handleModels(w, r)
	case (path == "/" || path == "/health" || path == "/healthz") && r.Method == http.MethodGet:
		handleHealth(w, r)
	default:
		sendError(w, "Not Found", "invalid_request_error", "not_found", http.StatusNotFound)
	}
}

func main() {
	log.Println("ChatGPT no-auth text proxy starting...")
	log.Printf("Models: auto (default), gpt-4o, gpt-4o-mini, gpt-4.1-mini; aliases: gpt-5, o3")
	if authKey == "" {
		log.Println("AUTH_KEY is empty: API is open without authentication")
	}
	initRateLimit()

	server := &http.Server{
		Addr:         ":" + port,
		Handler:      withMiddleware(router),
		ReadTimeout:  60 * time.Second,
		WriteTimeout: 0,
		IdleTimeout:  120 * time.Second,
	}

	go func() {
		sigChan := make(chan os.Signal, 1)
		signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
		<-sigChan
		log.Println("Shutting down gracefully...")
		stopRateLimit()
		ctx, cancel := context.WithTimeout(context.Background(), drainTimeout)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			log.Printf("Shutdown error: %v", err)
		}
	}()

	log.Printf("ChatGPT no-auth proxy listening on port %s", port)
	log.Printf("OpenAI base URL: http://localhost:%s/v1", port)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("Server error: %v", err)
	}
}
