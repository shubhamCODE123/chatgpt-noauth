package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	requirementsPrefix       = "gAAAAAC"
	proofPrefix              = "gAAAAAB"
	maxPowAttempts           = 500_000
	defaultUserAgent         = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:141.0) Gecko/20100101 Firefox/141.0"
	browserDataBuild         = "prod-e0e6637ebf1dbe024371aece17ddd0057b5734fa"
	defaultScriptSrc         = "https://chatgpt.com/cdn/assets/manifest-8b7f218b.js"
	defaultSentinelScriptSrc = "https://chatgpt.com/sentinel/20260810913b/sdk.js"
)

type browserProfile struct {
	userAgent  string
	scriptSrc  string
	dataBuild  string
	perfNow    float64
	sid        string
	now        time.Time
	nowMillis  float64
	tzName     string
	utcOffset  string
	screenW    int
	screenH    int
	hardwareN  int
	install    int
	language   string
	languages  string
	document   string
	windowKey  string
	navKey     string
	navValue   string
	searchKeys string
}

func newBrowserProfile() *browserProfile {
	now := time.Now()
	return &browserProfile{
		userAgent: defaultUserAgent,
		scriptSrc: defaultScriptSrc,
		dataBuild: browserDataBuild,
		perfNow:   round3(800 + rand.Float64()*(24000-800)),
		sid:       newUUID(),
		now:       now,
		nowMillis: float64(now.UnixMilli()),
		tzName:    now.Location().String(),
		utcOffset: now.Format("-0700"),
		screenW:   1366,
		screenH:   768,
		hardwareN: 8,
		install:   1,
		language:  "en-US",
		languages: "en-US,en",
		document:  "body",
		windowKey: "origin",
		navKey:    "platform",
		navValue:  "Linux x86_64",
	}
}

func round3(v float64) float64 {
	return float64(int64(v*1000+0.5)) / 1000
}

func jsDateString(t time.Time) string {
	tzname := t.Location().String()
	offset := t.Format("-0700")
	if offset == "+0000" {
		tzname = "Coordinated Universal Time"
	} else if tzname == "" {
		tzname = "Coordinated Universal Time"
	}
	return t.Format("Mon Jan 02 2006 15:04:05") + " GMT" + offset + " (" + tzname + ")"
}

func (p *browserProfile) buildConfig(attempt, elapsedMs int) []any {
	return []any{
		p.screenW + p.screenH,
		jsDateString(p.now),
		nil,
		attempt,
		p.userAgent,
		p.scriptSrc,
		p.dataBuild,
		p.language,
		p.languages,
		elapsedMs,
		p.navKey + "\u2212" + p.navValue,
		p.document,
		p.windowKey,
		p.perfNow,
		p.sid,
		p.searchKeys,
		p.hardwareN,
		p.nowMillis,
		0, 0, 0, 0, 0, 0,
		p.install,
	}
}

func b64JSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	raw := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	return base64.StdEncoding.EncodeToString(raw), nil
}

func buildRequirementsBlob(p *browserProfile) (string, error) {
	encoded, err := b64JSON(p.buildConfig(1, 0))
	if err != nil {
		return "", err
	}
	return requirementsPrefix + encoded, nil
}

func fnvHex(seed string) string {
	h := uint32(2166136261)
	for _, r := range seed {
		h ^= uint32(r)
		h *= 16777619
	}
	h ^= h >> 16
	h *= 2246822507
	h ^= h >> 13
	h *= 3266489909
	h ^= h >> 16
	return fmt.Sprintf("%08x", h)
}

func solvePow(seed, difficulty string, p *browserProfile, maxAttempts int, deadline time.Time) (string, bool) {
	if maxAttempts <= 0 {
		maxAttempts = maxPowAttempts
	}
	base := p.buildConfig(0, 0)
	diffLen := len(difficulty)
	started := time.Now()

	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt&0xff == 0 && !deadline.IsZero() && time.Now().After(deadline) {
			return "", false
		}
		cfg := make([]any, len(base))
		copy(cfg, base)
		cfg[3] = attempt
		cfg[9] = int(time.Since(started).Milliseconds())
		answer, err := b64JSON(cfg)
		if err != nil {
			continue
		}
		hash := fnvHex(seed + answer)
		prefix := hash
		if diffLen < len(prefix) {
			prefix = prefix[:diffLen]
		}
		if prefix <= difficulty {
			return answer + "~S", true
		}
	}
	return "", false
}

type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || string(b) == "null" {
		*f = ""
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flexString(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err == nil {
		*f = flexString(n.String())
		return nil
	}
	*f = flexString(strings.TrimSpace(string(b)))
	return nil
}

type turnstileSpec struct {
	Required bool   `json:"required"`
	Dx       string `json:"dx"`
}

type powSpec struct {
	Required   bool       `json:"required"`
	Seed       string     `json:"seed"`
	Difficulty flexString `json:"difficulty"`
}

type sentinelPrepareResponse struct {
	PrepareToken string         `json:"prepare_token"`
	Persona      string         `json:"persona"`
	ProofOfWork  *powSpec       `json:"proofofwork"`
	Turnstile    *turnstileSpec `json:"turnstile"`
}

type sentinelFinalizeResponse struct {
	Token   string `json:"token"`
	Persona string `json:"persona"`
}

func readSentinelPrepare(body []byte) (sentinelPrepareResponse, error) {
	var out sentinelPrepareResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf("chat-requirements prepare returned invalid JSON: %w", err)
	}
	if out.ProofOfWork == nil {
		out.ProofOfWork = &powSpec{}
	}
	if out.Turnstile == nil {
		out.Turnstile = &turnstileSpec{}
	}
	return out, nil
}

func numericString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return strings.TrimSpace(string(raw))
}

var turnstileFailureRe = regexp.MustCompile(`^\d+: `)

func validateTurnstileToken(token string) error {
	if token == "" || strings.HasPrefix(token, "TIMEOUT") {
		return fmt.Errorf("empty or timed-out turnstile token")
	}
	decoded, err := base64.StdEncoding.DecodeString(token)
	if err == nil && turnstileFailureRe.Match(decoded) {
		return fmt.Errorf("turnstile solver failed: %s", truncateString(string(decoded), 400))
	}
	return nil
}

func truncateString(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n <= 0 {
		return ""
	}
	return s[:n]
}

func parseDifficultyValue(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	case nil:
		return ""
	default:
		return fmt.Sprint(t)
	}
}
