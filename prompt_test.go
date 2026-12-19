package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExtractContent(t *testing.T) {
	if got := extractContent(json.RawMessage(`"hello"`)); got != "hello" {
		t.Fatalf("string content = %q", got)
	}
	parts := json.RawMessage(`[{"type":"text","text":"one"},{"type":"image_url","text":"ignored"},{"type":"input_text","text":"two"},{"type":"","text":"three"},{"type":"text"}]`)
	if got := extractContent(parts); got != "one\ntwo\nthree" {
		t.Fatalf("parts content = %q", got)
	}
	if got := extractContent(nil); got != "" {
		t.Fatalf("empty content = %q", got)
	}
}

func TestFlattenMessages(t *testing.T) {
	msgs := []chatMessage{
		{Role: "system", Content: json.RawMessage(`"You are helpful."`)},
		{Role: "user", Content: json.RawMessage(`"Hello"`)},
		{Role: "assistant", Content: json.RawMessage(`"Hi"`)},
		{Role: "developer", Content: json.RawMessage(`"Be brief."`)},
		{Role: "user", Content: json.RawMessage(`[{"type":"text","text":"How are you?"}]`)},
	}
	got := flattenMessages(msgs, "fallback")
	want := "System instruction: You are helpful.\nBe brief.\n\nUser: Hello\nAssistant: Hi\nUser: How are you?\n\nAssistant:"
	if got != want {
		t.Fatalf("prompt = %q, want %q", got, want)
	}
	if got := flattenMessages(msgs, "ignored"); strings.Contains(got, "ignored") {
		t.Fatalf("system prompt should be overridden when messages include system text: %q", got)
	}
	if got := flattenMessages([]chatMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}}, "Be terse."); got != "System instruction: Be terse.\n\nUser: hi\n\nAssistant:" {
		t.Fatalf("fallback system prompt = %q", got)
	}
}

func TestFlattenMessagesEmpty(t *testing.T) {
	if got := flattenMessages(nil, "  "); got != defaultEmptyPrompt {
		t.Fatalf("empty prompt = %q", got)
	}
}

func TestPromptCaps(t *testing.T) {
	header := "System instruction: " + strings.Repeat("s", 500)
	body := "User: " + strings.Repeat("é", 400_000) + "\n\nAssistant:"
	out := capPrompt(header + "\n\n" + body)
	if !fitsPrompt(out) {
		t.Fatalf("capped prompt does not fit limits: chars=%d bytes=%d", len([]rune(out)), len(out))
	}
	if !strings.Contains(out, truncationMarker) {
		t.Fatalf("missing truncation marker")
	}
	if !strings.HasSuffix(out, "Assistant:") {
		t.Fatalf("expected suffix retained, got tail %q", out[len(out)-20:])
	}
}
