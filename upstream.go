package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	chatBaseURL       = "https://chatgpt.com"
	mwebURL           = chatBaseURL + "/unauth-mweb"
	sentinelURL       = mwebURL + "/sentinel/chat-requirements"
	conversationPrep  = mwebURL + "/conversation/prepare"
	conversationUpd   = mwebURL + "/conversation/updates"
	mwebSourceNDJSON  = "application/vnd.openai.conversation-source+ndjson"
	formContentType   = "application/x-www-form-urlencoded;charset=UTF-8"
	jsonContentType   = "application/json;charset=UTF-8"
	initialConvState  = `{"messages":[],"parentMessageId":"client-created-root","safety":{"dismissedInterventionIds":[]},"userMessageCount":0}`
	clientContextJSON = `{"app_name":"chatgpt.com","has_web_push_capabilities":true,"is_dark_mode":false,"web_push_notification_permission":"default","page_height":900,"page_width":1600,"pixel_ratio":1,"screen_height":768,"screen_width":1366,"time_since_loaded":4}`
	retryOwnerJSON    = `{"mode":"anonymous","sessionEpoch":null}`
)

var upstreamTransport = func() *http.Transport {
	tr, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true}
	}
	cloned := tr.Clone()
	cloned.MaxIdleConns = 100
	cloned.MaxIdleConnsPerHost = 32
	cloned.ForceAttemptHTTP2 = true
	return cloned
}()

type upstreamError struct {
	Status                int
	Message               string
	Body                  string
	Stale                 bool
	SubmissionUnavailable bool
}

func (e *upstreamError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Status != 0 {
		return fmt.Sprintf("upstream request failed with status %d", e.Status)
	}
	return "upstream request failed"
}

func upstreamStatusOf(err error) int {
	var ue *upstreamError
	if errors.As(err, &ue) && ue.Status > 0 {
		return ue.Status
	}
	return 0
}

func bodySnippet(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return truncateString(s, 400)
}

func newUpstreamStatusError(label string, status int, body string) *upstreamError {
	msg := fmt.Sprintf("%s failed %d", label, status)
	if snip := bodySnippet(body); snip != "" {
		msg += ": " + snip
	}
	return &upstreamError{Status: status, Message: msg, Body: body}
}

var (
	docAffinityRe     = regexp.MustCompile(`data-conversation-document-affinity="([^"]+)"`)
	workerVersionRe   = regexp.MustCompile(`data-worker-version-id="([A-Za-z0-9._-]{1,64})"`)
	workerOverrideRe  = regexp.MustCompile(`data-worker-version-override="([^"]*)"`)
	streamProtocolRe  = regexp.MustCompile(`data-conversation-stream-protocol="([^"]*)"`)
	sessionIDInputRe  = regexp.MustCompile(`<input[^>]*name="oai-session-id"[^>]*value="([^"]{1,100})"`)
	sessionIDJSONRe   = regexp.MustCompile(`"sessionId":"([0-9a-fA-F-]{36})"`)
	scriptSrcAttrRe   = regexp.MustCompile(`(?i)<script[^>]+src=["']([^"']+)["']`)
	pageScriptPathRe  = regexp.MustCompile(`https?://[A-Za-z0-9._~:/?#\[\]@!$&'()*+,;=%-]+?\.js(?:\?[^"'\\\s<>]*)?|/[A-Za-z0-9._/-]+\.js`)
	mwebScriptAllowed = func(u string) bool {
		low := strings.ToLower(u)
		return strings.Contains(low, "/cdn/assets/") || strings.Contains(low, "/unauth-mweb/")
	}
)

type mwebSession struct {
	client         *http.Client
	jar            http.CookieJar
	profile        *browserProfile
	sessionID      string
	docAffinity    string
	workerVersion  string
	workerOverride string
	streamProtocol string
	scriptSrcs     []string
}

func newMwebSession(ctx context.Context) (*mwebSession, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	s := &mwebSession{
		client:    &http.Client{Jar: jar, Transport: upstreamTransport},
		jar:       jar,
		profile:   newBrowserProfile(),
		sessionID: newUUID(),
	}
	if err := s.bootstrap(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *mwebSession) bootstrap(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, chatBaseURL+"/", nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", s.profile.userAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "en-US,en;q=0.9")
	req.Header.Set("Upgrade-Insecure-Requests", "1")
	req.Header.Set("Sec-Fetch-Dest", "document")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Site", "none")

	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("chatgpt.com bootstrap request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("chatgpt.com bootstrap read failed: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return newUpstreamStatusError("chatgpt.com bootstrap", resp.StatusCode, string(body))
	}
	s.parseDocument(string(body))
	s.ensureCookies()

	if s.docAffinity == "" || s.workerVersion == "" {
		return fmt.Errorf("chatgpt.com bootstrap did not return conversation document credentials")
	}
	if s.workerOverride == "" {
		s.workerOverride = `web-mobile-prod="` + s.workerVersion + `"`
	}
	if s.streamProtocol == "" {
		s.streamProtocol = "2"
	}
	if len(s.scriptSrcs) == 0 {
		s.scriptSrcs = []string{defaultScriptSrc}
	}
	hasSentinelSDK := false
	for _, src := range s.scriptSrcs {
		if strings.Contains(src, "/sentinel/") && strings.HasSuffix(strings.SplitN(src, "?", 2)[0], "/sdk.js") {
			hasSentinelSDK = true
			break
		}
	}
	if !hasSentinelSDK {
		s.scriptSrcs = append([]string{defaultSentinelScriptSrc}, s.scriptSrcs...)
	}
	return nil
}

func (s *mwebSession) parseDocument(page string) {
	if m := docAffinityRe.FindStringSubmatch(page); len(m) > 1 {
		s.docAffinity = html.UnescapeString(m[1])
	}
	if m := workerVersionRe.FindStringSubmatch(page); len(m) > 1 {
		s.workerVersion = html.UnescapeString(m[1])
	}
	if m := workerOverrideRe.FindStringSubmatch(page); len(m) > 1 {
		s.workerOverride = html.UnescapeString(m[1])
	}
	if m := streamProtocolRe.FindStringSubmatch(page); len(m) > 1 {
		s.streamProtocol = html.UnescapeString(m[1])
	}
	if m := sessionIDInputRe.FindStringSubmatch(page); len(m) > 1 {
		s.sessionID = html.UnescapeString(m[1])
	} else if m := sessionIDJSONRe.FindStringSubmatch(page); len(m) > 1 {
		s.sessionID = m[1]
	}
	s.scriptSrcs = extractScriptSrcs(page)
}

func extractScriptSrcs(page string) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(raw string) {
		raw = strings.TrimSpace(html.UnescapeString(strings.TrimSpace(raw)))
		if raw == "" {
			return
		}
		if strings.HasPrefix(raw, "//") {
			raw = "https:" + raw
		} else if strings.HasPrefix(raw, "/") {
			raw = chatBaseURL + raw
		} else if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
			return
		}
		raw = strings.ReplaceAll(raw, `\/`, "/")
		if seen[raw] || !mwebScriptAllowed(raw) || len(out) >= 120 {
			return
		}
		seen[raw] = true
		out = append(out, raw)
	}

	for _, m := range scriptSrcAttrRe.FindAllStringSubmatch(page, -1) {
		if len(m) > 1 {
			add(m[1])
		}
	}
	normalized := strings.ReplaceAll(html.UnescapeString(page), `\/`, "/")
	for _, m := range pageScriptPathRe.FindAllString(normalized, -1) {
		add(m)
	}
	return out
}

func (s *mwebSession) ensureCookies() {
	base, err := url.Parse(chatBaseURL + "/")
	if err != nil {
		return
	}
	have := make(map[string]string)
	for _, c := range s.jar.Cookies(base) {
		have[c.Name] = c.Value
	}
	want := []*http.Cookie{}
	if have["oai-mweb-route"] == "" {
		want = append(want, &http.Cookie{Name: "oai-mweb-route", Value: "1", Path: "/", Domain: "chatgpt.com"})
	}
	if have["oai-mweb-origin"] == "" {
		want = append(want, &http.Cookie{Name: "oai-mweb-origin", Value: "1", Path: "/", Domain: "chatgpt.com"})
	}
	if have["oai-did"] == "" {
		want = append(want, &http.Cookie{Name: "oai-did", Value: newUUID(), Path: "/", Domain: "chatgpt.com"})
	}
	if len(want) > 0 {
		s.jar.SetCookies(base, want)
	}
}

func (s *mwebSession) commonHeaders(referer string) http.Header {
	h := make(http.Header)
	h.Set("User-Agent", s.profile.userAgent)
	h.Set("Accept-Language", "en-US,en;q=0.9")
	h.Set("Origin", chatBaseURL)
	if referer == "" {
		referer = chatBaseURL + "/"
	}
	h.Set("Referer", referer)
	h.Set("X-Web-Mobile-Conversation-Renderer", "octane")
	h.Set("X-Web-Mobile-Conversation-Source", "2")
	h.Set("X-Web-Mobile-Entity-Link-Colors", "1")
	h.Set("x-openai-beacon-google-auth", "1")
	h.Set("x-oai-turn-trace-id", newUUID())
	h.Set("OAI-Session-Id", s.sessionID)
	if s.workerOverride != "" {
		h.Set("Cloudflare-Workers-Version-Overrides", s.workerOverride)
	}
	protocol := s.streamProtocol
	if protocol == "" {
		protocol = "2"
	}
	h.Set("X-Web-Mobile-Conversation-Stream-Protocol", protocol)
	return h
}

func (s *mwebSession) documentHeaders() http.Header {
	h := make(http.Header)
	if s.workerVersion != "" {
		h.Set("X-Web-Mobile-Document-Worker-Version", s.workerVersion)
	}
	if s.docAffinity != "" {
		h.Set("X-Web-Mobile-Conversation-Document-Affinity", s.docAffinity)
	}
	return h
}

func (s *mwebSession) postJSONOnce(ctx context.Context, endpoint string, payload any) ([]byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(raw)))
	if err != nil {
		return nil, err
	}
	for k, vals := range s.commonHeaders(chatBaseURL + "/") {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", jsonContentType)

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("upstream request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, fmt.Errorf("upstream response read failed: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		label := "chat-requirements request"
		if strings.Contains(endpoint, "/prepare") && strings.Contains(endpoint, "chat-requirements") {
			label = "chat-requirements prepare"
		} else if strings.Contains(endpoint, "chat-requirements/finalize") {
			label = "chat-requirements finalize"
		}
		return nil, newUpstreamStatusError(label, resp.StatusCode, string(body))
	}
	return body, nil
}

func (s *mwebSession) postJSONRetry(ctx context.Context, endpoint string, payload any) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		body, err := s.postJSONOnce(ctx, endpoint, payload)
		if err == nil {
			return body, nil
		}
		lastErr = err
		var ue *upstreamError
		if !errors.As(err, &ue) || (ue.Status != 429 && ue.Status != 502 && ue.Status != 503 && ue.Status != 504) || attempt == 2 {
			return nil, err
		}
		delay := time.Duration(3*(attempt+1)) * time.Second
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return nil, lastErr
}

type sentinelTokens struct {
	requirements string
	prepare      string
	proof        string
	turnstile    string
}

func (s *mwebSession) sentinel(ctx context.Context) (sentinelTokens, error) {
	var out sentinelTokens
	p, err := buildRequirementsBlob(s.profile)
	if err != nil {
		return out, err
	}

	prepareRaw, err := s.postJSONRetry(ctx, sentinelURL+"/prepare", map[string]any{"p": p})
	if err != nil {
		return out, err
	}
	prepared, err := readSentinelPrepare(prepareRaw)
	if err != nil {
		return out, err
	}
	out.prepare = prepared.PrepareToken

	finalize := map[string]any{"prepare_token": prepared.PrepareToken}
	if prepared.ProofOfWork.Required && prepared.ProofOfWork.Seed != "" && prepared.ProofOfWork.Difficulty != "" {
		answer, ok := solvePow(prepared.ProofOfWork.Seed, string(prepared.ProofOfWork.Difficulty), s.profile, maxPowAttempts, time.Now().Add(30*time.Second))
		if !ok {
			return out, &upstreamError{Status: http.StatusBadGateway, Message: "proof-of-work did not converge before the deadline"}
		}
		out.proof = proofPrefix + answer
		finalize["proofofwork"] = out.proof
	}
	if prepared.Turnstile.Required {
		if prepared.Turnstile.Dx == "" {
			return out, &upstreamError{Status: http.StatusBadGateway, Message: "chat-requirements requested a Turnstile challenge without a program"}
		}
		token, ok := processTurnstileNew(prepared.Turnstile.Dx, p, s.profile.userAgent, s.scriptSrcs)
		if !ok {
			return out, &upstreamError{Status: http.StatusBadGateway, Message: "Turnstile challenge solver did not resolve a token"}
		}
		if err := validateTurnstileToken(token); err != nil {
			return out, &upstreamError{Status: http.StatusBadGateway, Message: err.Error()}
		}
		out.turnstile = token
		finalize["turnstile"] = token
	}

	finalRaw, err := s.postJSONRetry(ctx, sentinelURL+"/finalize", finalize)
	if err != nil {
		return out, err
	}
	var finalized sentinelFinalizeResponse
	if err := json.Unmarshal(finalRaw, &finalized); err != nil {
		return out, fmt.Errorf("chat-requirements finalize returned invalid JSON: %w", err)
	}
	if finalized.Token == "" {
		return out, &upstreamError{Status: http.StatusBadGateway, Message: "chat-requirements finalize returned no token"}
	}
	out.requirements = finalized.Token
	return out, nil
}

func localTimezone() (string, string) {
	now := time.Now()
	name, offset := now.Zone()
	if name == "" {
		name = "UTC"
	}
	minutes := offset / 60
	return name, strconv.Itoa(minutes)
}

type formPair struct {
	key   string
	value string
}

func encodeOrderedForm(pairs []formPair) string {
	var b strings.Builder
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(url.QueryEscape(p.key))
		b.WriteByte('=')
		b.WriteString(url.QueryEscape(p.value))
	}
	return b.String()
}

func (s *mwebSession) conversationPrepare(ctx context.Context) (string, error) {
	tzName, tzOffset := localTimezone()
	form := encodeOrderedForm([]formPair{
		{"conversationState", initialConvState},
		{"clientContextualInfo", clientContextJSON},
		{"timezone", tzName},
		{"timezoneOffsetMinutes", tzOffset},
		{"oai-session-id", s.sessionID},
		{"conversationRetryOwner", retryOwnerJSON},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, conversationPrep+"?lightweight_authenticated=0", strings.NewReader(form))
	if err != nil {
		return "", err
	}
	for k, vals := range s.commonHeaders(chatBaseURL + "/") {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Content-Type", formContentType)
	req.Header.Set("x-web-mobile-prepare-state", "none")
	req.Header.Set("x-web-mobile-prepare-reason", "initial")

	resp, err := s.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("conversation prepare request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", fmt.Errorf("conversation prepare read failed: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		ue := newUpstreamStatusError("conversation prepare", resp.StatusCode, string(body))
		if resp.StatusCode == http.StatusConflict || (resp.StatusCode == http.StatusForbidden && strings.Contains(strings.ToLower(string(body)), "affinity")) {
			ue.Stale = true
		}
		return "", ue
	}
	var payload struct {
		ConduitToken string `json:"conduit_token"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return "", fmt.Errorf("conversation prepare returned invalid JSON: %w", err)
	}
	if payload.ConduitToken == "" {
		return "", &upstreamError{Status: http.StatusBadGateway, Message: "conversation prepare returned no conduit token"}
	}
	return payload.ConduitToken, nil
}

func classifyUpdateError(status int, body string) *upstreamError {
	lower := strings.ToLower(body)
	ue := newUpstreamStatusError("conversation updates", status, body)
	if status == http.StatusBadRequest && strings.Contains(body, "source_submission_unavailable") {
		ue.SubmissionUnavailable = true
	}
	if status == http.StatusConflict || (status == http.StatusForbidden && strings.Contains(lower, "affinity")) {
		ue.Stale = true
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		ue.Message = fmt.Sprintf("conversation updates rejected (%d): %s", status, bodySnippet(body))
	}
	return ue
}

func (s *mwebSession) conversationUpdates(ctx context.Context, prompt string, tokens sentinelTokens, conduit string, onDelta func(string)) (string, error) {
	tzName, tzOffset := localTimezone()
	form := encodeOrderedForm([]formPair{
		{"conversationState", initialConvState},
		{"messageMetadata", "{}"},
		{"oai-session-id", s.sessionID},
		{"imageAttachments", "[]"},
		{"pendingImageUploads", "[]"},
		{"prompt", prompt},
		{"chatRequirementsToken", tokens.requirements},
		{"proofToken", tokens.proof},
		{"turnstileToken", tokens.turnstile},
		{"telemetryToken", ""},
		{"timingToken", "[1,null]"},
		{"__web_mobile_instant_query", "1"},
		{"clientContextualInfo", clientContextJSON},
		{"imageSaveData", "off"},
		{"imageEffectiveType", "4g"},
		{"timezone", tzName},
		{"timezoneOffsetMinutes", tzOffset},
		{"chatRequirementsPrepareToken", tokens.prepare},
		{"sessionObserverToken", ""},
		{"conversationRetryOwner", retryOwnerJSON},
		{"assistantMessageId", "pending-" + newUUID()},
		{"userMessageId", newUUID()},
	})
	endpoint := conversationUpd + "?lightweight_authenticated=0&operationId=" + url.QueryEscape(newUUID())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form))
	if err != nil {
		return "", err
	}
	for k, vals := range s.commonHeaders(chatBaseURL + "/") {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Accept", mwebSourceNDJSON)
	req.Header.Set("Content-Type", formContentType)
	req.Header.Set("x-conduit-token", conduit)
	req.Header.Set("x-web-mobile-prepare-state", "success")
	for k, vals := range s.documentHeaders() {
		for _, v := range vals {
			req.Header.Set(k, v)
		}
	}

	resp, err := s.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("conversation updates request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return "", classifyUpdateError(resp.StatusCode, string(body))
	}
	ctype := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(ctype, "ndjson") {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return "", &upstreamError{Status: http.StatusBadGateway, Message: "conversation updates returned unexpected content type: " + ctype + ": " + bodySnippet(string(body))}
	}
	return consumeConversationStream(resp.Body, onDelta)
}

func consumeConversationStream(body io.Reader, onDelta func(string)) (string, error) {
	parser := newSourceParser()
	reader := bufio.NewReaderSize(body, 64*1024)
	var accumulated strings.Builder
	var streamErr error
	finished := false

	handleEvents := func(events []streamEvent) bool {
		for _, ev := range events {
			switch ev.Kind {
			case "delta":
				if ev.Delta != "" {
					accumulated.WriteString(ev.Delta)
					if onDelta != nil {
						onDelta(ev.Delta)
					}
				}
			case "error":
				streamErr = eventFailureError(ev)
				return true
			case "done":
				return true
			}
		}
		return false
	}

	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			if handleEvents(parser.feed(string(line))) {
				finished = true
				break
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				if len(parser.buffer) > 0 {
					if handleEvents(parser.feed("\n")) {
						finished = true
					}
				}
				break
			}
			return "", fmt.Errorf("conversation stream read failed: %w", readErr)
		}
	}
	_ = finished

	if streamErr != nil {
		return "", streamErr
	}
	if parser.failure != nil {
		ue := &upstreamError{Status: http.StatusBadGateway, Message: "conversation update failed: " + (parser.failure["reason"]) + " (status " + (parser.failure["status"]) + ")"}
		if parser.failure["reason"] == "source_submission_unavailable" {
			ue.Status = http.StatusBadRequest
			ue.SubmissionUnavailable = true
		}
		if n, err := strconv.Atoi(parser.failure["status"]); err == nil && n >= 400 && n <= 599 {
			ue.Status = n
		}
		return "", ue
	}
	if !(parser.done || parser.terminated) {
		return "", &upstreamError{Status: http.StatusBadGateway, Message: "conversation stream ended before completion"}
	}
	final := parser.answer()
	if final == "" {
		final = accumulated.String()
	}
	return final, nil
}

func eventFailureError(ev streamEvent) *upstreamError {
	ue := &upstreamError{Status: http.StatusBadGateway, Message: ev.Message}
	if ev.Failure != nil {
		if ev.Failure["reason"] == "source_submission_unavailable" {
			ue.Status = http.StatusBadRequest
			ue.SubmissionUnavailable = true
		}
		if n, err := strconv.Atoi(ev.Failure["status"]); err == nil && n >= 400 && n <= 599 {
			ue.Status = n
		}
		if strings.Contains(strings.ToLower(ev.Message), "affinity") {
			ue.Stale = true
		}
	}
	return ue
}

func (s *mwebSession) runOnce(ctx context.Context, prompt string, onDelta func(string)) (string, error) {
	tokens, err := s.sentinel(ctx)
	if err != nil {
		return "", err
	}
	conduit, err := s.conversationPrepare(ctx)
	if err != nil {
		return "", err
	}
	return s.conversationUpdates(ctx, prompt, tokens, conduit, onDelta)
}

func doChat(ctx context.Context, prompt string, onDelta func(string)) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, upstreamTimeout)
	defer cancel()

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		session, err := newMwebSession(ctx)
		if err != nil {
			lastErr = err
			break
		}
		emitted := false
		var forward func(string)
		if onDelta != nil {
			forward = func(delta string) {
				emitted = true
				onDelta(delta)
			}
		}
		result, err := session.runOnce(ctx, prompt, forward)
		if err == nil {
			return result, nil
		}
		lastErr = err
		var ue *upstreamError
		if attempt == 0 && !emitted && errors.As(err, &ue) && (ue.Stale || ue.SubmissionUnavailable) {
			continue
		}
		break
	}
	if lastErr == nil {
		lastErr = errors.New("upstream request failed")
	}
	return "", lastErr
}
