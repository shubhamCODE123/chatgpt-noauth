package main

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestBuildRequirementsBlob(t *testing.T) {
	p := newBrowserProfile()
	blob, err := buildRequirementsBlob(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(blob, requirementsPrefix) {
		t.Fatalf("blob prefix = %q", blob[:min(12, len(blob))])
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(blob, requirementsPrefix))
	if err != nil {
		t.Fatal(err)
	}
	var cfg []any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg) != 25 {
		t.Fatalf("config slots = %d, want 25", len(cfg))
	}
	if cfg[3].(float64) != 1 || cfg[9].(float64) != 0 {
		t.Fatalf("initial attempt/elapsed = %v/%v", cfg[3], cfg[9])
	}
}

func TestSolvePow(t *testing.T) {
	p := newBrowserProfile()
	answer, ok := solvePow("seed-value", "ffffffff", p, 5, time.Now().Add(time.Second))
	if !ok {
		t.Fatal("expected a solution for permissive difficulty")
	}
	if !strings.HasSuffix(answer, "~S") {
		t.Fatalf("answer suffix = %q", answer)
	}
	candidate := strings.TrimSuffix(answer, "~S")
	if fnvHex("seed-value"+candidate) > "ffffffff" {
		t.Fatal("solution does not satisfy difficulty")
	}
}

func TestReadSentinelPrepareFlexibleDifficulty(t *testing.T) {
	out, err := readSentinelPrepare([]byte(`{"prepare_token":"pt","proofofwork":{"required":true,"seed":"s","difficulty":"0000"},"turnstile":{"required":true,"dx":"abc"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if out.PrepareToken != "pt" || !out.ProofOfWork.Required || string(out.ProofOfWork.Difficulty) != "0000" {
		t.Fatalf("unexpected prepare: %+v", out)
	}
	if !out.Turnstile.Required || out.Turnstile.Dx != "abc" {
		t.Fatalf("unexpected turnstile: %+v", out.Turnstile)
	}
	out2, err := readSentinelPrepare([]byte(`{"proofofwork":{"difficulty":123}}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(out2.ProofOfWork.Difficulty) != "123" || out2.Turnstile == nil || out2.ProofOfWork == nil {
		t.Fatalf("numeric difficulty = %+v", out2)
	}
}

func TestValidateTurnstileToken(t *testing.T) {
	if err := validateTurnstileToken(""); err == nil {
		t.Fatal("empty token should fail")
	}
	if err := validateTurnstileToken("TIMEOUT: x"); err == nil {
		t.Fatal("timeout token should fail")
	}
	if err := validateTurnstileToken("abc"); err != nil {
		t.Fatalf("ordinary token rejected: %v", err)
	}
	fail := base64.StdEncoding.EncodeToString([]byte("123: failure"))
	if err := validateTurnstileToken(fail); err == nil {
		t.Fatal("encoded failure token should be rejected")
	}
}
