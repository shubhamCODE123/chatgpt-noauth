package main

import (
	"strings"
	"testing"
)

func collectKindsAndDeltas(events []streamEvent) ([]string, string) {
	var kinds []string
	var text strings.Builder
	for _, ev := range events {
		kinds = append(kinds, ev.Kind)
		if ev.Kind == "delta" {
			text.WriteString(ev.Delta)
		}
	}
	return kinds, text.String()
}

func TestSourceParserNDJSON(t *testing.T) {
	p := newSourceParser()
	input := strings.Join([]string{
		`{"type":"control","detail":{"kind":"started"}}`,
		`{"type":"control","detail":{"kind":"conversation-id","conversationId":"conv-123"}}`,
		`{"type":"content","messageId":"m1","revision":1,"mode":"append","markdown":"po"}`,
		`{"type":"content","messageId":"m1","revision":2,"mode":"append","markdown":"ng"}`,
		`{"type":"end"}`,
	}, "\n") + "\n"
	events := p.feed(input)
	kinds, text := collectKindsAndDeltas(events)
	if text != "pong" {
		t.Fatalf("streamed text = %q", text)
	}
	if p.answer() != "pong" {
		t.Fatalf("answer = %q", p.answer())
	}
	if p.conversationID != "conv-123" {
		t.Fatalf("conversationID = %q", p.conversationID)
	}
	if !containsString(kinds, "done") || !containsString(kinds, "control") {
		t.Fatalf("event kinds = %v", kinds)
	}
}

func TestSourceParserDILFallbackMarkdown(t *testing.T) {
	p := newSourceParser()
	events := p.feed(`{"type":"content","messageId":"m1","revision":1,"markdown":"","dil":{"fallbackMarkdown":"Hello **world**"}}` + "\n")
	_, text := collectKindsAndDeltas(events)
	if text != "Hello **world**" {
		t.Fatalf("fallback text = %q", text)
	}
}

func TestUnescapeMarkdownPreservesCode(t *testing.T) {
	in := `a\*b \_c\_ and ` + "`x\\*y`" + ` end`
	got := unescapeMarkdown(in)
	want := `a*b _c_ and ` + "`x\\*y`" + ` end`
	if got != want {
		t.Fatalf("unescape = %q, want %q", got, want)
	}
}
