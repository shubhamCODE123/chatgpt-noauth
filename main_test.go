package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResolveModel(t *testing.T) {
	cases := []struct {
		in, canonical, response string
		ok                      bool
	}{
		{"", "auto", "auto", true},
		{"auto", "auto", "auto", true},
		{"gpt-4o", "gpt-4o", "gpt-4o", true},
		{"gpt-4o-mini", "gpt-4o-mini", "gpt-4o-mini", true},
		{"gpt-4.1-mini", "gpt-4.1-mini", "gpt-4.1-mini", true},
		{"gpt-5", "auto", "gpt-5", true},
		{" o3 ", "auto", "o3", true},
		{"unknown-model", "", "", false},
	}
	for _, tc := range cases {
		canonical, response, ok := resolveModel(tc.in)
		if canonical != tc.canonical || response != tc.response || ok != tc.ok {
			t.Fatalf("resolveModel(%q) = (%q,%q,%v), want (%q,%q,%v)", tc.in, canonical, response, ok, tc.canonical, tc.response, tc.ok)
		}
	}
}

func TestModelsEndpoint(t *testing.T) {
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	withMiddleware(router).ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
	var body struct {
		Object string        `json:"object"`
		Data   []openAIModel `json:"data"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Object != "list" || len(body.Data) != len(exposedModels) {
		t.Fatalf("unexpected models response: %+v", body)
	}
}

func TestModelsEndpointNotFound(t *testing.T) {
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/models/nope", nil)
	withMiddleware(router).ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d body=%s", rr.Code, rr.Body.String())
	}
}

func TestAuthMiddleware(t *testing.T) {
	old := authKey
	defer func() { authKey = old }()
	authKey = "secret-key"

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	withMiddleware(router).ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("missing auth status = %d", rr.Code)
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer secret-key")
	withMiddleware(router).ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("bearer auth status = %d", rr.Code)
	}

	for _, path := range []string{"/", "/health", "/healthz"} {
		rr = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, path, nil)
		withMiddleware(router).ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s should bypass auth, status = %d", path, rr.Code)
		}
	}
}

func TestChatCompletionValidation(t *testing.T) {
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{bad json`))
	req.Header.Set("Content-Type", "application/json")
	withMiddleware(router).ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("invalid json status = %d body=%s", rr.Code, rr.Body.String())
	}

	rr = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"nope","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	withMiddleware(router).ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "unsupported_model") {
		t.Fatalf("unsupported model status = %d body=%s", rr.Code, rr.Body.String())
	}
}

func TestPublicStatusForError(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{context.DeadlineExceeded, http.StatusGatewayTimeout},
		{&upstreamError{Status: http.StatusTooManyRequests}, http.StatusTooManyRequests},
		{&upstreamError{Status: http.StatusBadRequest}, http.StatusBadRequest},
		{&upstreamError{Status: http.StatusForbidden}, http.StatusBadGateway},
		{&upstreamError{Status: http.StatusConflict}, http.StatusBadGateway},
		{&upstreamError{Status: http.StatusServiceUnavailable}, http.StatusServiceUnavailable},
		{context.Canceled, http.StatusBadGateway},
	}
	for _, tc := range cases {
		if got := publicStatusForError(tc.err); got != tc.want {
			t.Fatalf("publicStatusForError(%v) = %d, want %d", tc.err, got, tc.want)
		}
	}
}

func TestNotFoundAndOptions(t *testing.T) {
	rr := httptest.NewRecorder()
	withMiddleware(router).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/does-not-exist", nil))
	if rr.Code != http.StatusNotFound {
		t.Fatalf("not found status = %d", rr.Code)
	}

	rr = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodOptions, "/v1/chat/completions", nil)
	withMiddleware(router).ServeHTTP(rr, req)
	if rr.Code != http.StatusOK || rr.Header().Get("Access-Control-Allow-Origin") == "" {
		t.Fatalf("options status = %d headers=%v", rr.Code, rr.Header())
	}
}
