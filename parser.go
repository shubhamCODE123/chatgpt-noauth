package main

import (
	"encoding/json"
	"html"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

type streamEvent struct {
	Kind    string
	Delta   string
	Name    string
	Text    string
	Message string
	Failure map[string]string
	Attrs   map[string]any
	Sources []sourceRef
}

type sourceRef struct {
	Title       string `json:"title"`
	URL         string `json:"url"`
	Attribution string `json:"attribution"`
}

type sourceParser struct {
	buffer         string
	emitted        string
	texts          map[string]string
	textOrder      []string
	lastMessageID  string
	conversationID string
	messageID      string
	done           bool
	terminated     bool
	failure        map[string]string
	controls       []string
	status         []string
	sources        []sourceRef
}

func newSourceParser() *sourceParser {
	return &sourceParser{texts: make(map[string]string)}
}

func (p *sourceParser) answer() string {
	if len(p.texts) == 0 || len(p.textOrder) == 0 {
		return ""
	}
	key := p.textOrder[len(p.textOrder)-1]
	return unescapeMarkdown(p.texts[key])
}

func (p *sourceParser) feed(data string) []streamEvent {
	p.buffer += data
	var events []streamEvent
	for {
		nl := strings.IndexByte(p.buffer, '\n')
		if nl < 0 {
			break
		}
		line := strings.TrimSpace(p.buffer[:nl])
		p.buffer = p.buffer[nl+1:]
		events = append(events, p.line(line)...)
	}
	return events
}

func decodeJSONMap(line string) (map[string]any, bool) {
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, false
	}
	return m, true
}

func anyString(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return t.String()
	case bool:
		if t {
			return "true"
		}
		return "false"
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	default:
		return ""
	}
}

func mapValue(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func (p *sourceParser) line(line string) []streamEvent {
	if line == "" {
		return nil
	}
	event, ok := decodeJSONMap(line)
	if !ok {
		return nil
	}
	switch anyString(event["type"]) {
	case "content":
		return p.content(event)
	case "shared":
		return p.shared(anyString(event["html"]))
	case "control":
		return p.control(event)
	case "end":
		p.terminated = true
		events := p.flushTail()
		return append(events, streamEvent{Kind: "done"})
	case "diagnostic":
		name := anyString(event["kind"])
		if name == "" {
			name = "diagnostic"
		}
		payload := anyString(event["payload"])
		if name == "source_submission_unavailable" {
			p.failure = map[string]string{"reason": name, "status": "400", "payload": payload}
			return []streamEvent{{
				Kind:    "error",
				Message: "conversation update failed: " + name + " (" + payload + ")",
				Failure: cloneStringMap(p.failure),
			}}
		}
		return []streamEvent{{Kind: "control", Name: name, Attrs: map[string]any{}}}
	case "error":
		detail := mapValue(event["detail"])
		message := anyString(event["message"])
		if message == "" {
			message = anyString(detail["kind"])
		}
		if message == "" {
			message = anyString(event["detailText"])
		}
		if message == "" {
			message = "stream error"
		}
		p.failure = map[string]string{"reason": message, "status": ""}
		return []streamEvent{{
			Kind:    "error",
			Message: "conversation update failed: " + message,
			Failure: cloneStringMap(p.failure),
		}}
	}
	return nil
}

func cloneStringMap(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (p *sourceParser) content(event map[string]any) []streamEvent {
	messageID := anyString(event["messageId"])
	markdown, _ := event["markdown"].(string)
	if markdown == "" {
		dil := mapValue(event["dil"])
		fallback := anyString(event["fallbackMarkdown"])
		if _, ok := event["fallbackMarkdown"].(string); !ok && dil != nil {
			fallback = anyString(dil["fallbackMarkdown"])
		}
		if fallback != "" {
			if messageID != "" {
				p.setText(messageID, fallback)
				p.lastMessageID = messageID
			}
			return p.deltaEvents()
		}
	}
	if messageID != "" {
		if _, exists := p.texts[messageID]; !exists {
			p.setText(messageID, "")
		}
	}
	if anyString(event["mode"]) == "append" && messageID != "" {
		p.setText(messageID, p.texts[messageID]+markdown)
	} else if messageID != "" {
		p.setText(messageID, markdown)
	}
	if messageID != "" {
		p.lastMessageID = messageID
	}
	return p.deltaEvents()
}

func (p *sourceParser) setText(key, value string) {
	if _, exists := p.texts[key]; !exists {
		p.textOrder = append(p.textOrder, key)
	}
	p.texts[key] = value
}

func walkEmitted(emitted, full string) (string, string) {
	if full == emitted {
		return "", emitted
	}
	if len([]rune(full)) < len([]rune(emitted)) && strings.HasPrefix(emitted, full) {
		return "", emitted
	}
	oldRunes := []rune(emitted)
	newRunes := []rune(full)
	i, j := 0, 0
	for i < len(oldRunes) && j < len(newRunes) {
		oldC, newC := oldRunes[i], newRunes[j]
		if oldC == newC {
			i++
			j++
			continue
		}
		if unicode.IsSpace(oldC) && unicode.IsSpace(newC) {
			for i < len(oldRunes) && unicode.IsSpace(oldRunes[i]) {
				i++
			}
			for j < len(newRunes) && unicode.IsSpace(newRunes[j]) {
				j++
			}
			continue
		}
		if unicode.IsSpace(newC) {
			j++
			continue
		}
		if unicode.IsSpace(oldC) {
			i++
			continue
		}
		break
	}
	return string(newRunes[j:]), full
}

func (p *sourceParser) deltaEvents() []streamEvent {
	full := p.answer()
	delta, newEmitted := walkEmitted(p.emitted, full)
	p.emitted = newEmitted
	if strings.HasSuffix(delta, "\\") {
		delta = delta[:len(delta)-1]
		if len(full) > 0 {
			p.emitted = full[:len(full)-1]
		} else {
			p.emitted = ""
		}
	}
	if delta == "" {
		return nil
	}
	return []streamEvent{{Kind: "delta", Delta: delta}}
}

func (p *sourceParser) flushTail() []streamEvent {
	full := p.answer()
	if len([]rune(full)) > len([]rune(p.emitted)) && strings.HasPrefix(full, p.emitted) {
		rest := full[len(p.emitted):]
		p.emitted = full
		if rest != "" {
			return []streamEvent{{Kind: "delta", Delta: rest}}
		}
	}
	return nil
}

func (p *sourceParser) control(event map[string]any) []streamEvent {
	detail := mapValue(event["detail"])
	name := anyString(detail["kind"])
	if name == "" {
		name = "control"
	}
	var events []streamEvent
	if name == "conversation-id" {
		if v := anyString(detail["conversationId"]); v != "" {
			p.conversationID = v
		}
	} else if name == "failed" {
		reason := anyString(detail["failureReason"])
		if reason == "" {
			reason = anyString(detail["reason"])
		}
		status := anyString(detail["status"])
		origin := anyString(detail["origin"])
		p.failure = map[string]string{"reason": reason, "status": status, "origin": origin}
		msg := "conversation update failed: " + reasonOrUnknown(reason) + " (status " + statusOrUnknown(status) + ")"
		events = append(events, streamEvent{
			Kind:    "error",
			Message: msg,
			Failure: cloneStringMap(p.failure),
		})
		return events
	} else if name == "terminal-received" || name == "complete" || name == "message-stream-complete" {
		p.terminated = true
		if name == "terminal-received" || name == "complete" {
			p.done = p.done || name == "complete"
		}
	}
	p.controls = append(p.controls, name)
	if p.terminated || p.done {
		events = append(events, p.flushTail()...)
	}
	events = append(events, streamEvent{Kind: "control", Name: name, Attrs: detail})
	return events
}

func reasonOrUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func statusOrUnknown(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

var (
	sourceControlRe  = regexp.MustCompile(`(?is)<span\b[^>]*data-conversation-control="([^"]+)"([^>]*)>`)
	sourceDocCtrlRe  = regexp.MustCompile(`(?is)data-conversation-control="([^"]+)"((?:\s+data-[a-z-]+="[^"]*")+)`)
	sourceAttrRe     = regexp.MustCompile(`data-([a-z-]+)="([^"]*)"`)
	sourceShimmerRe  = regexp.MustCompile(`data-text-shimmer-text="([^"]*)"`)
	sourceShimmer2Re = regexp.MustCompile(`data-text-shimmer-text="[^"]*">([^<]+)</span>`)
	sourcePayloadRe  = regexp.MustCompile(`data-assistant-sources-payload="([^"]*)"`)
)

func (p *sourceParser) shared(htmlText string) []streamEvent {
	var events []streamEvent
	matches := sourceControlRe.FindAllStringSubmatch(htmlText, -1)
	if len(matches) == 0 {
		matches = sourceDocCtrlRe.FindAllStringSubmatch(htmlText, -1)
	}
	for _, match := range matches {
		name := match[1]
		attrs := map[string]any{}
		for _, am := range sourceAttrRe.FindAllStringSubmatch(match[2], -1) {
			attrs[am[1]] = am[2]
		}
		p.controls = append(p.controls, name)
		switch name {
		case "conversation-id":
			if v := anyString(attrs["conversation-id"]); v != "" {
				p.conversationID = v
			}
		case "message-stream-complete":
			if v := anyString(attrs["conversation-id"]); v != "" {
				p.conversationID = v
			}
			p.terminated = true
			if v := anyString(attrs["message-id"]); v != "" {
				p.messageID = v
			}
		case "terminal-received", "complete":
			p.terminated = true
			if v := anyString(attrs["message-id"]); v != "" {
				p.messageID = v
			}
			if name == "complete" {
				p.done = true
			}
		case "failed":
			p.failure = map[string]string{
				"reason": anyString(attrs["failure-reason"]),
				"status": anyString(attrs["failure-status"]),
				"origin": anyString(attrs["failure-origin"]),
			}
		}
		events = append(events, streamEvent{Kind: "control", Name: name, Attrs: attrs})
	}
	for _, re := range []*regexp.Regexp{sourceShimmer2Re, sourceShimmerRe} {
		for _, m := range re.FindAllStringSubmatch(htmlText, -1) {
			text := strings.TrimSpace(html.UnescapeString(m[1]))
			if text != "" && !containsString(p.status, text) {
				p.status = append(p.status, text)
				events = append(events, streamEvent{Kind: "status", Text: text})
			}
		}
	}
	var found []sourceRef
	seen := map[string]bool{}
	for _, m := range sourcePayloadRe.FindAllStringSubmatch(htmlText, -1) {
		var payload []map[string]any
		if json.Unmarshal([]byte(html.UnescapeString(m[1])), &payload) != nil {
			continue
		}
		for _, item := range payload {
			ref := sourceRef{
				Title:       anyString(item["title"]),
				URL:         anyString(item["url"]),
				Attribution: anyString(item["attribution"]),
			}
			key := ref.URL + "\x00" + ref.Title
			if seen[key] {
				continue
			}
			seen[key] = true
			found = append(found, ref)
		}
	}
	if len(found) > 0 && !sameSources(found, p.sources) {
		p.sources = found
		events = append(events, streamEvent{Kind: "sources", Sources: append([]sourceRef(nil), found...)})
	}
	if p.failure != nil {
		events = append(events, streamEvent{
			Kind:    "error",
			Message: "conversation update failed: " + reasonOrUnknown(p.failure["reason"]) + " (status " + statusOrUnknown(p.failure["status"]) + ")",
			Failure: cloneStringMap(p.failure),
		})
	} else if p.done {
		events = append(events, p.flushTail()...)
		events = append(events, streamEvent{Kind: "done"})
	}
	return events
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func sameSources(a, b []sourceRef) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sortedSourceKeys(m map[string]sourceRef) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

var markdownCodeRe = regexp.MustCompile("(```[\\s\\S]*?```|`[^`\\n]+`)")

const mdPunctuation = "!\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~"

func unescapePunctuation(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	runes := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(runes); i++ {
		if runes[i] == '\\' && i+1 < len(runes) && strings.ContainsRune(mdPunctuation, runes[i+1]) {
			b.WriteRune(runes[i+1])
			i++
			continue
		}
		b.WriteRune(runes[i])
	}
	return b.String()
}

func unescapeMarkdown(text string) string {
	if !strings.ContainsRune(text, '\\') {
		return text
	}
	locs := markdownCodeRe.FindAllStringIndex(text, -1)
	if len(locs) == 0 {
		return unescapePunctuation(text)
	}
	var b strings.Builder
	b.Grow(len(text))
	pos := 0
	for _, loc := range locs {
		b.WriteString(unescapePunctuation(text[pos:loc[0]]))
		b.WriteString(text[loc[0]:loc[1]])
		pos = loc[1]
	}
	b.WriteString(unescapePunctuation(text[pos:]))
	return b.String()
}
