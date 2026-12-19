package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	systemPrefix       = "System instruction:"
	promptMaxChars     = 110_000
	promptMaxBytes     = 110_000
	truncationMarker   = "[... earlier conversation omitted to fit the prompt limit ...]"
	defaultEmptyPrompt = "Hello"
)

func extractContent(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	first := raw[0]
	for first == ' ' || first == '\t' || first == '\r' || first == '\n' {
		raw = raw[1:]
		if len(raw) == 0 {
			return ""
		}
		first = raw[0]
	}
	switch first {
	case '"':
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
	case '[':
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &parts) == nil {
			texts := make([]string, 0, len(parts))
			for _, p := range parts {
				if (p.Type == "text" || p.Type == "input_text" || p.Type == "") && p.Text != "" {
					texts = append(texts, p.Text)
				}
			}
			return strings.Join(texts, "\n")
		}
	}
	return ""
}

func flattenMessages(messages []chatMessage, systemPrompt string) string {
	var chunks []string
	var systemBits []string
	for _, msg := range messages {
		role := strings.TrimSpace(msg.Role)
		if role == "" {
			role = "user"
		}
		text := extractContent(msg.Content)
		if text == "" {
			continue
		}
		if role == "system" || role == "developer" {
			systemBits = append(systemBits, text)
			continue
		}
		label := "Assistant"
		if role == "user" {
			label = "User"
		}
		chunks = append(chunks, fmt.Sprintf("%s: %s", label, text))
	}
	header := strings.Join(systemBits, "\n")
	if header == "" {
		header = strings.TrimSpace(systemPrompt)
	}
	full := ""
	if header != "" {
		full = systemPrefix + " " + header
	}
	body := ""
	if len(chunks) > 0 {
		body = strings.Join(chunks, "\n") + "\n\nAssistant:"
	}
	return capParts(full, body)
}

func joinParts(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, "\n\n")
}

func fitsPrompt(text string) bool {
	if utf8.RuneCountInString(text) > promptMaxChars {
		return false
	}
	return len(text) <= promptMaxBytes
}

func truncateSafe(text string, maxChars, maxBytes int) string {
	if utf8.RuneCountInString(text) > maxChars {
		i := 0
		for pos := range text {
			if i == maxChars {
				text = text[:pos]
				break
			}
			i++
		}
	}
	if len(text) > maxBytes {
		cut := text[:maxBytes]
		for len(cut) > 0 && !utf8.ValidString(cut) {
			cut = cut[:len(cut)-1]
		}
		text = cut
	}
	return text
}

func capParts(header, body string) string {
	text := strings.TrimSpace(joinParts(header, body))
	if text == "" {
		return defaultEmptyPrompt
	}
	if fitsPrompt(text) {
		return text
	}

	head := header
	for head != "" && !fitsPrompt(joinParts(head, truncationMarker)) {
		runes := []rune(head)
		head = string(runes[:len(runes)/2])
	}
	if !fitsPrompt(joinParts(head, truncationMarker)) {
		return truncateSafe(text, promptMaxChars, promptMaxBytes)
	}

	bodyRunes := []rune(body)
	lo, hi := 0, len(bodyRunes)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		candidate := joinParts(head, truncationMarker, string(bodyRunes[len(bodyRunes)-mid:]))
		if fitsPrompt(candidate) {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	suffix := string(bodyRunes[len(bodyRunes)-lo:])
	out := joinParts(head, truncationMarker, suffix)
	if out == "" {
		return defaultEmptyPrompt
	}
	return out
}

func capPrompt(text string) string {
	if fitsPrompt(text) {
		return text
	}
	if strings.HasPrefix(text, systemPrefix) {
		head, body, found := strings.Cut(text, "\n\n")
		if found {
			return capParts(head, body)
		}
		return capParts(text, "")
	}
	return capParts("", text)
}
