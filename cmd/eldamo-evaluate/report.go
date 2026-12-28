package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

type summaryGroup struct {
	label          string
	totalCount     int
	okCount        int
	sumDurationMs  int64
	sumOutputTok   int
	sumThoughtTok  int
	sumCostUSD     float64
	translateMinMs int64
	translateMaxMs int64
	translateCnt   int
	neologismMinMs int64
	neologismMaxMs int64
	neologismCnt   int
	twoPathOK      int
}

func formatRange(minMs, maxMs int64, count int) string {
	if count == 0 {
		return "—"
	}
	if count == 1 || minMs == maxMs {
		return fmt.Sprintf("%.1f s", float64(minMs)/1000.0)
	}
	return fmt.Sprintf("%.1f–%.1f s", float64(minMs)/1000.0, float64(maxMs)/1000.0)
}

// FormatSummaryMarkdown formats grouped per-configuration summary rows ready to
// paste into docs/model-evaluation.md.
func FormatSummaryMarkdown(results []EvalResult) string {
	order := make([]string, 0)
	groups := make(map[string]*summaryGroup)

	for _, r := range results {
		g, ok := groups[r.Label]
		if !ok {
			g = &summaryGroup{label: r.Label}
			groups[r.Label] = g
			order = append(order, r.Label)
		}
		g.totalCount++
		if !r.OK {
			continue
		}
		g.okCount++
		g.sumDurationMs += r.DurationMs
		g.sumOutputTok += r.CompletionTokens
		g.sumThoughtTok += r.ThoughtTokens
		g.sumCostUSD += r.CostUSD

		switch strings.ToLower(r.Skill) {
		case "translate":
			if g.translateCnt == 0 || r.DurationMs < g.translateMinMs {
				g.translateMinMs = r.DurationMs
			}
			if g.translateCnt == 0 || r.DurationMs > g.translateMaxMs {
				g.translateMaxMs = r.DurationMs
			}
			g.translateCnt++
		case "neologism":
			if g.neologismCnt == 0 || r.DurationMs < g.neologismMinMs {
				g.neologismMinMs = r.DurationMs
			}
			if g.neologismCnt == 0 || r.DurationMs > g.neologismMaxMs {
				g.neologismMaxMs = r.DurationMs
			}
			g.neologismCnt++
			if r.HasTwoPaths {
				g.twoPathOK++
			}
		}
	}

	var sb strings.Builder
	sb.WriteString("| Configuration | OK | Avg Latency | Translate Range | Neologism Range | Avg Output | Avg Thinking | Total Est. Cost | 2-Path Delimiters |\n")
	sb.WriteString("| :--- | :---: | ---: | ---: | ---: | ---: | ---: | ---: | :---: |\n")

	for _, key := range order {
		g := groups[key]
		avgMs := int64(0)
		avgOut := 0
		avgThink := 0
		if g.okCount > 0 {
			avgMs = g.sumDurationMs / int64(g.okCount)
			avgOut = g.sumOutputTok / g.okCount
			avgThink = g.sumThoughtTok / g.okCount
		}
		twoPath := "—"
		if g.neologismCnt > 0 {
			twoPath = fmt.Sprintf("%d/%d", g.twoPathOK, g.neologismCnt)
		}
		fmt.Fprintf(&sb, "| `%s` | %d/%d | %d ms | %s | %s | %d | %d | $%.5f | %s |\n",
			g.label,
			g.okCount, g.totalCount,
			avgMs,
			formatRange(g.translateMinMs, g.translateMaxMs, g.translateCnt),
			formatRange(g.neologismMinMs, g.neologismMaxMs, g.neologismCnt),
			avgOut,
			avgThink,
			g.sumCostUSD,
			twoPath,
		)
	}
	return sb.String()
}

// FormatDetailMarkdown formats per-prompt rows aligned with docs/model-evaluation.md's
// Results log table.
func FormatDetailMarkdown(date string, results []EvalResult) string {
	var sb strings.Builder
	sb.WriteString("| Date | Prompt | Model label | Thinking | Prompt tokens | Completion tokens | Thought tokens | Latency | $ cost | 2-Path / Status |\n")
	sb.WriteString("| :--- | :--- | :--- | :--- | ---: | ---: | ---: | ---: | ---: | :--- |\n")

	for _, r := range results {
		thinking := r.ThinkingLevel
		if thinking == "" {
			thinking = "default"
		}
		status := "ok"
		if !r.OK {
			status = "ERR: " + strings.ReplaceAll(r.Error, "|", "/")
		} else if strings.EqualFold(r.Skill, "neologism") {
			if r.HasTwoPaths {
				status = "ok (2-path)"
			} else {
				status = "ok (missing 2-path)"
			}
		}
		promptCell := fmt.Sprintf("`%s` %s", r.PromptID, strings.ReplaceAll(r.PromptText, "|", "/"))
		fmt.Fprintf(&sb, "| %s | %s | `%s` | `%s` | %d | %d | %d | %d ms | $%.5f | %s |\n",
			date,
			promptCell,
			r.Label,
			thinking,
			r.PromptTokens,
			r.CompletionTokens,
			r.ThoughtTokens,
			r.DurationMs,
			r.CostUSD,
			status,
		)
	}
	return sb.String()
}

// WriteJSONReport persists the full EvalResult slice (including FullOutput) to path.
func WriteJSONReport(path string, results []EvalResult) error {
	data, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal JSON report: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write JSON report %q: %w", path, err)
	}
	return nil
}
