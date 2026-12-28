package skills

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

// ── Cost estimation ──────────────────────────────────────────────────────────

// ModelPricing holds approximate USD list price per 1,000,000 tokens for a
// specific hosted model.
type ModelPricing struct {
	PromptPerMillionUSD     float64
	CompletionPerMillionUSD float64
}

// knownPricing is a small, easily-extended table of approximate USD list
// pricing per 1M tokens for hosted models used by this server. Local
// backends (llama.cpp, mlx) are intentionally absent — they have no
// per-token USD cost, and EstimateCostUSD correctly returns 0 for any model
// not present here.
//
// IMPORTANT: these figures are approximate list prices and may drift from
// Google's published pricing over time (region, committed-use discounts,
// and price changes are not reflected). Verify against
// https://cloud.google.com/vertex-ai/generative-ai/pricing before relying
// on EstimateCostUSD for anything beyond directional backend/model
// comparison (see docs/model-evaluation.md) — this is not a billing
// reconciliation tool. Extend this table when a hosted Gemma 4 model
// (eldamo-server-3k0, Phase 5) is priced in.
var knownPricing = map[string]ModelPricing{
	"gemini-3.1-flash-lite": {PromptPerMillionUSD: 0.10, CompletionPerMillionUSD: 0.40},
	"gemini-3.5-flash-lite": {PromptPerMillionUSD: 0.54, CompletionPerMillionUSD: 4.50},
	"gemini-4-hydrogen":     {PromptPerMillionUSD: 1.50, CompletionPerMillionUSD: 7.50},
	"gemini-helium":         {PromptPerMillionUSD: 1.50, CompletionPerMillionUSD: 7.50},
}

// EstimateCostUSD returns the estimated USD cost of usage based on
// knownPricing, keyed by usage.Model. Vertex AI bills both response
// (CompletionTokens) and reasoning (ThoughtTokens) at the output token rate.
// Returns 0 for a nil usage or for any model not present in knownPricing — the
// expected/correct result for local backends (llama.cpp, mlx), which have no
// per-token USD cost.
func EstimateCostUSD(usage *Usage) float64 {
	if usage == nil {
		return 0
	}
	pricing, ok := knownPricing[usage.Model]
	if !ok {
		return 0
	}
	promptCost := float64(usage.PromptTokens) / 1_000_000 * pricing.PromptPerMillionUSD
	outputTokens := usage.CompletionTokens + usage.ThoughtTokens
	completionCost := float64(outputTokens) / 1_000_000 * pricing.CompletionPerMillionUSD
	return promptCost + completionCost
}

// ── Usage logging ────────────────────────────────────────────────────────────

// UsageLogLine formats the structured usage/cost/latency accounting line for
// a single LLM-backed skill invocation. Exported (rather than folded
// directly into LogUsage) so tests can assert on its content without
// intercepting the log package's writer.
//
// usage may be nil if the backend never reported usage before failing (e.g.
// a connection error before any response was received) — the line still
// reports skill/user/status/latency/error in that case, with backend/model
// shown as "?" and token counts/cost as 0.
func UsageLogLine(skill, user string, usage *Usage, latency time.Duration, callErr error) string {
	status := "ok"
	if callErr != nil {
		status = "error"
	}
	backend, model := "?", "?"
	var promptTokens, completionTokens, totalTokens int
	var cost float64
	if usage != nil {
		backend, model = usage.Backend, usage.Model
		promptTokens, completionTokens, totalTokens = usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens
		cost = EstimateCostUSD(usage)
	}
	line := fmt.Sprintf(
		"[Usage] skill=%s user=%q status=%s backend=%s model=%s prompt_tokens=%d completion_tokens=%d total_tokens=%d latency=%s cost_usd=%.6f",
		skill, user, status, backend, model, promptTokens, completionTokens, totalTokens, latency, cost)
	if callErr != nil {
		line += fmt.Sprintf(" err=%v", callErr)
	}
	return line
}

// LogUsage emits one structured slog record (event="a2a_skill_completed")
// recording token/cost/latency accounting for a single A2A skill invocation
// (name-generate, translate, or neologism), regardless of backend — powering
// Cloud Logging queries and the eldamo_a2a_skills Cloud Monitoring metric.
// Called on every invocation, success or failure.
func LogUsage(skill, user string, usage *Usage, latency time.Duration, callErr error) {
	status := "ok"
	ok := true
	level := slog.LevelInfo
	if callErr != nil {
		status = "error"
		ok = false
		level = slog.LevelWarn
	}

	backend, model := "unknown", ""
	var promptTokens, completionTokens, thoughtTokens, totalTokens int
	var cost float64
	if usage != nil {
		if usage.Backend != "" {
			backend = usage.Backend
		}
		model = usage.Model
		promptTokens = usage.PromptTokens
		completionTokens = usage.CompletionTokens
		thoughtTokens = usage.ThoughtTokens
		totalTokens = usage.TotalTokens
		cost = EstimateCostUSD(usage)
	}

	attrs := []any{
		"event", "a2a_skill_completed",
		"skill", skill,
		"sub", user,
		"status", status,
		"ok", ok,
		"backend", backend,
		"model", model,
		"prompt_tokens", promptTokens,
		"completion_tokens", completionTokens,
		"thought_tokens", thoughtTokens,
		"total_tokens", totalTokens,
		"duration_ms", latency.Milliseconds(),
		"cost_usd", cost,
	}
	if callErr != nil {
		attrs = append(attrs, "error", callErr.Error())
	}

	slog.Default().Log(context.Background(), level, "a2a skill completed", attrs...)
}
