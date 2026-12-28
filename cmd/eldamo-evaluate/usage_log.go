package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ghchinoy/eldamoapi/internal/skills"
)

// UsageRecord captures token, latency, and cost metrics parsed from a single
// eldamoapi server log line (structured JSON event="a2a_skill_completed" or
// legacy "[Usage] ..." format).
type UsageRecord struct {
	Skill            string
	Backend          string
	Model            string
	PromptTokens     int
	CompletionTokens int
	ThoughtTokens    int
	TotalTokens      int
	DurationMs       int64
	CostUSD          float64
	OK               bool
	Error            string
}

type jsonUsageLog struct {
	Event            string  `json:"event"`
	Skill            string  `json:"skill"`
	Backend          string  `json:"backend"`
	Model            string  `json:"model"`
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	ThoughtTokens    int     `json:"thought_tokens"`
	TotalTokens      int     `json:"total_tokens"`
	DurationMs       int64   `json:"duration_ms"`
	CostUSD          float64 `json:"cost_usd"`
	OK               bool    `json:"ok"`
	Error            string  `json:"error"`
}

// parseUsageLine attempts to parse either a structured slog JSON record with
// event="a2a_skill_completed" or a legacy "[Usage] ..." line.
func parseUsageLine(line string) (UsageRecord, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return UsageRecord{}, false
	}

	// Structured JSON line from internal/skills.LogUsage.
	if start := strings.IndexByte(trimmed, '{'); start >= 0 {
		var entry jsonUsageLog
		if err := json.Unmarshal([]byte(trimmed[start:]), &entry); err == nil && entry.Event == "a2a_skill_completed" {
			rec := UsageRecord{
				Skill:            entry.Skill,
				Backend:          entry.Backend,
				Model:            entry.Model,
				PromptTokens:     entry.PromptTokens,
				CompletionTokens: entry.CompletionTokens,
				ThoughtTokens:    entry.ThoughtTokens,
				TotalTokens:      entry.TotalTokens,
				DurationMs:       entry.DurationMs,
				CostUSD:          entry.CostUSD,
				OK:               entry.OK,
				Error:            entry.Error,
			}
			if rec.CostUSD == 0 && rec.Model != "" {
				rec.CostUSD = skills.EstimateCostUSD(&skills.Usage{
					Backend:          rec.Backend,
					Model:            rec.Model,
					PromptTokens:     rec.PromptTokens,
					CompletionTokens: rec.CompletionTokens,
					ThoughtTokens:    rec.ThoughtTokens,
					TotalTokens:      rec.TotalTokens,
				})
			}
			return rec, true
		}
	}

	// Structured slog text line from telemetry.NewLogger() outside Cloud Run:
	// time=... level=INFO msg="a2a skill completed" event=a2a_skill_completed skill=...
	if strings.Contains(trimmed, "event=a2a_skill_completed") {
		rec := parseKVFields(trimmed)
		if rec.Skill != "" {
			if rec.CostUSD == 0 && rec.Model != "" {
				rec.CostUSD = skills.EstimateCostUSD(&skills.Usage{
					Backend:          rec.Backend,
					Model:            rec.Model,
					PromptTokens:     rec.PromptTokens,
					CompletionTokens: rec.CompletionTokens,
					ThoughtTokens:    rec.ThoughtTokens,
					TotalTokens:      rec.TotalTokens,
				})
			}
			return rec, true
		}
	}

	// Legacy "[Usage] skill=... backend=... model=..." fallback.
	if idx := strings.Index(trimmed, "[Usage]"); idx >= 0 {
		rec := parseKVFields(trimmed[idx+len("[Usage]"):])
		if rec.Skill != "" {
			return rec, true
		}
	}

	return UsageRecord{}, false
}

// parseKVFields parses space-separated key=value tokens (handling double-quoted
// values with spaces, as emitted by slog.TextHandler and legacy [Usage] lines).
func parseKVFields(line string) UsageRecord {
	rec := UsageRecord{OK: true}
	for _, token := range splitKVTokens(line) {
		k, v, ok := strings.Cut(token, "=")
		if !ok {
			continue
		}
		v = strings.Trim(v, `"`)
		switch k {
		case "skill":
			rec.Skill = v
		case "status":
			rec.OK = v == "ok"
		case "ok":
			rec.OK = v == "true"
		case "backend":
			rec.Backend = v
		case "model":
			rec.Model = v
		case "prompt_tokens":
			rec.PromptTokens, _ = strconv.Atoi(v)
		case "completion_tokens":
			rec.CompletionTokens, _ = strconv.Atoi(v)
		case "thought_tokens":
			rec.ThoughtTokens, _ = strconv.Atoi(v)
		case "total_tokens":
			rec.TotalTokens, _ = strconv.Atoi(v)
		case "duration_ms":
			rec.DurationMs, _ = strconv.ParseInt(v, 10, 64)
		case "cost_usd":
			rec.CostUSD, _ = strconv.ParseFloat(v, 64)
		case "latency":
			if d, err := time.ParseDuration(v); err == nil {
				rec.DurationMs = d.Milliseconds()
			}
		case "err", "error":
			rec.Error = v
		}
	}
	return rec
}

// splitKVTokens splits s on whitespace while keeping double-quoted substrings
// (including escaped quotes) intact inside a single token.
func splitKVTokens(s string) []string {
	var tokens []string
	var cur strings.Builder
	inQuote := false
	escaped := false

	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && inQuote {
			escaped = true
			continue
		}
		if ch == '"' {
			inQuote = !inQuote
			cur.WriteByte(ch)
			continue
		}
		if !inQuote && (ch == ' ' || ch == '\t') {
			if cur.Len() > 0 {
				tokens = append(tokens, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(ch)
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

// parseUsageLogFile reads all a2a_skill_completed / [Usage] records from a
// server log file (used in --url --server-log mode).
func parseUsageLogFile(path string) ([]UsageRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open server log %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	var records []UsageRecord
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		if rec, ok := parseUsageLine(scanner.Text()); ok {
			records = append(records, rec)
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan server log %q: %w", path, err)
	}
	return records, nil
}

// usageLogCapture implements io.Writer to stream child eldamoapi stdout/stderr,
// extracting UsageRecords as each line completes.
type usageLogCapture struct {
	mu      sync.Mutex
	partial bytes.Buffer
	records []UsageRecord
	tail    []string // last few raw lines for startup error diagnostics
	notify  chan struct{}
}

func newUsageLogCapture() *usageLogCapture {
	return &usageLogCapture{
		notify: make(chan struct{}, 32),
	}
}

func (c *usageLogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.partial.Write(p)
	for {
		data := c.partial.Bytes()
		nl := bytes.IndexByte(data, '\n')
		if nl < 0 {
			break
		}
		line := string(data[:nl])
		c.partial.Next(nl + 1)

		c.tail = append(c.tail, line)
		if len(c.tail) > 25 {
			c.tail = c.tail[len(c.tail)-25:]
		}
		if rec, ok := parseUsageLine(line); ok {
			c.records = append(c.records, rec)
			select {
			case c.notify <- struct{}{}:
			default:
			}
		}
	}
	return len(p), nil
}

// WaitNext returns the next UsageRecord at index >= startIdx, waiting up to
// wait for child stderr to flush.
func (c *usageLogCapture) WaitNext(startIdx int, wait time.Duration) (UsageRecord, int, bool) {
	deadline := time.NewTimer(wait)
	defer deadline.Stop()

	for {
		c.mu.Lock()
		if len(c.records) > startIdx {
			rec := c.records[startIdx]
			next := startIdx + 1
			c.mu.Unlock()
			return rec, next, true
		}
		c.mu.Unlock()

		select {
		case <-c.notify:
		case <-deadline.C:
			return UsageRecord{}, startIdx, false
		}
	}
}

// Count returns the number of UsageRecords captured so far.
func (c *usageLogCapture) Count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.records)
}

// RecentLines returns a snapshot of the most recent raw server log lines.
func (c *usageLogCapture) RecentLines() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.tail, "\n")
}
