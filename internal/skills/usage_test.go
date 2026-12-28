package skills

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// ── TestEstimateCostUSD ───────────────────────────────────────────────────────

func TestEstimateCostUSD(t *testing.T) {
	t.Run("nil usage returns 0", func(t *testing.T) {
		if got := EstimateCostUSD(nil); got != 0 {
			t.Errorf("EstimateCostUSD(nil) = %v, want 0", got)
		}
	})

	t.Run("unknown model returns 0 (local backends)", func(t *testing.T) {
		usage := &Usage{Backend: "llama.cpp", Model: "eldamo-gemma-q4_k_m", PromptTokens: 1000, CompletionTokens: 500}
		if got := EstimateCostUSD(usage); got != 0 {
			t.Errorf("EstimateCostUSD(local model) = %v, want 0", got)
		}
	})

	t.Run("known model computes cost from token counts", func(t *testing.T) {
		usage := &Usage{
			Backend:          "vertex-gemini",
			Model:            "gemini-3.1-flash-lite",
			PromptTokens:     1_000_000,
			CompletionTokens: 1_000_000,
		}
		pricing := knownPricing["gemini-3.1-flash-lite"]
		want := pricing.PromptPerMillionUSD + pricing.CompletionPerMillionUSD
		if got := EstimateCostUSD(usage); got != want {
			t.Errorf("EstimateCostUSD(%+v) = %v, want %v", usage, got, want)
		}
	})

	t.Run("zero tokens costs zero even for a known model", func(t *testing.T) {
		usage := &Usage{Model: "gemini-3.1-flash-lite"}
		if got := EstimateCostUSD(usage); got != 0 {
			t.Errorf("EstimateCostUSD(zero tokens) = %v, want 0", got)
		}
	})

	t.Run("gemini-helium bills thought tokens at output rate", func(t *testing.T) {
		usage := &Usage{
			Backend:          "vertex-gemini",
			Model:            "gemini-helium",
			PromptTokens:     1_000_000,
			CompletionTokens: 500_000,
			ThoughtTokens:    500_000,
		}
		pricing := knownPricing["gemini-helium"]
		want := pricing.PromptPerMillionUSD + pricing.CompletionPerMillionUSD // 1.50 + 7.50 = 9.00
		if got := EstimateCostUSD(usage); got != want {
			t.Errorf("EstimateCostUSD(%+v) = %v, want %v", usage, got, want)
		}
	})

	t.Run("gemini-3.5-flash-lite and gemini-4-hydrogen have non-zero pricing", func(t *testing.T) {
		for _, model := range []string{"gemini-3.5-flash-lite", "gemini-4-hydrogen", "gemini-helium"} {
			got := EstimateCostUSD(&Usage{Model: model, PromptTokens: 1000, CompletionTokens: 1000})
			if got <= 0 {
				t.Errorf("EstimateCostUSD(%s) = %v, want > 0", model, got)
			}
		}
	})
}

// ── TestUsageLogLine ──────────────────────────────────────────────────────────

func TestUsageLogLine(t *testing.T) {
	t.Run("success line includes backend, model, tokens, cost", func(t *testing.T) {
		usage := &Usage{
			Backend:          "llama.cpp",
			Model:            "eldamo-gemma-q4_k_m",
			PromptTokens:     120,
			CompletionTokens: 40,
			TotalTokens:      160,
		}
		line := UsageLogLine("translate", "dev-user", usage, 2*time.Second, nil)

		for _, want := range []string{
			"skill=translate", `user="dev-user"`, "status=ok",
			"backend=llama.cpp", "model=eldamo-gemma-q4_k_m",
			"prompt_tokens=120", "completion_tokens=40", "total_tokens=160",
			"cost_usd=0.000000",
		} {
			if !strings.Contains(line, want) {
				t.Errorf("log line missing %q: %s", want, line)
			}
		}
		if strings.Contains(line, "err=") {
			t.Errorf("success line should not include err=: %s", line)
		}
	})

	t.Run("error line includes status=error and err=", func(t *testing.T) {
		line := UsageLogLine("neologism", "dev-user", nil, time.Second, errors.New("boom"))
		for _, want := range []string{"status=error", "backend=?", "model=?", "err=boom"} {
			if !strings.Contains(line, want) {
				t.Errorf("log line missing %q: %s", want, line)
			}
		}
	})

	t.Run("known model reflects non-zero cost", func(t *testing.T) {
		usage := &Usage{Model: "gemini-3.1-flash-lite", PromptTokens: 1_000_000, CompletionTokens: 1_000_000}
		line := UsageLogLine("translate", "dev-user", usage, time.Millisecond, nil)
		if strings.Contains(line, "cost_usd=0.000000") {
			t.Errorf("expected non-zero cost for a known hosted model: %s", line)
		}
	})
}

func TestLogUsage_StructuredJSON(t *testing.T) {
	var buf bytes.Buffer
	orig := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(orig) })

	LogUsage("neologism", "alice", &Usage{
		Backend:          "vertex-gemini",
		Model:            "gemini-helium",
		PromptTokens:     1000,
		CompletionTokens: 200,
		ThoughtTokens:    600,
		TotalTokens:      1800,
	}, 250*time.Millisecond, nil)

	var entry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatalf("LogUsage output is not valid JSON (%q): %v", buf.String(), err)
	}
	if entry["event"] != "a2a_skill_completed" || entry["skill"] != "neologism" || entry["sub"] != "alice" {
		t.Errorf("LogUsage JSON identity fields = %v, want event=a2a_skill_completed skill=neologism sub=alice", entry)
	}
	if entry["backend"] != "vertex-gemini" || entry["model"] != "gemini-helium" || entry["ok"] != true || entry["duration_ms"] != float64(250) {
		t.Errorf("LogUsage JSON metrics = %v, want backend=vertex-gemini model=gemini-helium ok=true duration_ms=250", entry)
	}
	if entry["thought_tokens"] != float64(600) || entry["total_tokens"] != float64(1800) {
		t.Errorf("LogUsage JSON token counts = %v, want thought_tokens=600 total_tokens=1800", entry)
	}
	if cost, _ := entry["cost_usd"].(float64); cost <= 0 {
		t.Errorf("LogUsage JSON cost_usd = %v, want > 0", entry["cost_usd"])
	}
}
