package main

import (
	"context"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
)

func TestLoadAndFilterPrompts(t *testing.T) {
	t.Run("embedded default suite loads 5 prompts", func(t *testing.T) {
		cases, err := loadPrompts("")
		if err != nil {
			t.Fatalf("loadPrompts(\"\") error: %v", err)
		}
		if len(cases) != 5 {
			t.Fatalf("len(cases) = %d, want 5", len(cases))
		}
		if got := len(filterPrompts(cases, "translate")); got != 3 {
			t.Errorf("translate prompts = %d, want 3", got)
		}
		if got := len(filterPrompts(cases, "neologism")); got != 2 {
			t.Errorf("neologism prompts = %d, want 2", got)
		}
	})

	t.Run("custom JSON prompt file", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "custom.json")
		raw := `[{"id":"x1","skill":"translate","text":"translate hello to quenya"}]`
		if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
			t.Fatalf("write temp prompts: %v", err)
		}
		cases, err := loadPrompts(p)
		if err != nil {
			t.Fatalf("loadPrompts(custom) error: %v", err)
		}
		if len(cases) != 1 || cases[0].ID != "x1" {
			t.Errorf("unexpected custom prompts: %+v", cases)
		}
	})
}

func TestParseMatrixSpecs(t *testing.T) {
	specs, err := ParseMatrixSpecs("gemini-3.5-flash-lite, gemini-4-hydrogen:MINIMAL, gemini-helium:auto")
	if err != nil {
		t.Fatalf("ParseMatrixSpecs error: %v", err)
	}
	if len(specs) != 3 {
		t.Fatalf("len(specs) = %d, want 3", len(specs))
	}
	if specs[0].Model != "gemini-3.5-flash-lite" || specs[0].ThinkingLevel != "" || specs[0].Label != "gemini-3.5-flash-lite (default)" {
		t.Errorf("specs[0] = %+v", specs[0])
	}
	if specs[1].Model != "gemini-4-hydrogen" || specs[1].ThinkingLevel != "MINIMAL" || specs[1].Label != "gemini-4-hydrogen (MINIMAL)" {
		t.Errorf("specs[1] = %+v", specs[1])
	}
	if specs[2].Model != "gemini-helium" || specs[2].ThinkingLevel != "AUTO" || specs[2].Label != "gemini-helium (AUTO)" {
		t.Errorf("specs[2] = %+v", specs[2])
	}

	if _, err := ParseMatrixSpecs("  ,  "); err == nil {
		t.Error("expected error for empty matrix")
	}
	if _, err := ParseMatrixSpecs("gemini-helium:"); err == nil {
		t.Error("expected error for trailing colon without thinking level")
	}
}

func TestParseUsageLine(t *testing.T) {
	t.Run("structured slog JSON with thought_tokens", func(t *testing.T) {
		line := `{"time":"2026-12-28T16:33:25Z","level":"INFO","msg":"a2a skill completed","event":"a2a_skill_completed","skill":"neologism","sub":"test-uid","status":"ok","ok":true,"backend":"vertex-gemini","model":"gemini-helium","prompt_tokens":3109,"completion_tokens":1324,"thought_tokens":1570,"total_tokens":6003,"duration_ms":15906,"cost_usd":0.0263685}`
		rec, ok := parseUsageLine(line)
		if !ok {
			t.Fatal("expected parseUsageLine to match JSON line")
		}
		if rec.Skill != "neologism" || rec.Model != "gemini-helium" || rec.ThoughtTokens != 1570 || rec.DurationMs != 15906 || !rec.OK {
			t.Errorf("unexpected parsed record: %+v", rec)
		}
		if rec.CostUSD <= 0 {
			t.Errorf("expected positive cost_usd, got %v", rec.CostUSD)
		}
	})

	t.Run("structured JSON falls back to skills.EstimateCostUSD when cost_usd omitted", func(t *testing.T) {
		line := `{"event":"a2a_skill_completed","skill":"translate","ok":true,"backend":"vertex-gemini","model":"gemini-helium","prompt_tokens":1000,"completion_tokens":200,"thought_tokens":300,"total_tokens":1500,"duration_ms":2000}`
		rec, ok := parseUsageLine(line)
		if !ok {
			t.Fatal("expected match")
		}
		if rec.CostUSD <= 0 {
			t.Errorf("expected computed cost > 0, got %v", rec.CostUSD)
		}
	})

	t.Run("structured slog text line (local dev format)", func(t *testing.T) {
		line := `time=2026-12-28T09:44:50.123-07:00 level=INFO msg="a2a skill completed" event=a2a_skill_completed skill=translate sub=bypass-user status=ok ok=true backend=vertex-gemini model=gemini-helium prompt_tokens=1250 completion_tokens=310 thought_tokens=120 total_tokens=1680 duration_ms=2450 cost_usd=0.0051`
		rec, ok := parseUsageLine(line)
		if !ok {
			t.Fatal("expected parseUsageLine to match slog text line")
		}
		if rec.Skill != "translate" || rec.Model != "gemini-helium" || rec.PromptTokens != 1250 || rec.CompletionTokens != 310 || rec.ThoughtTokens != 120 || rec.DurationMs != 2450 || !rec.OK {
			t.Errorf("unexpected slog text record: %+v", rec)
		}
		if rec.CostUSD != 0.0051 {
			t.Errorf("CostUSD = %v, want 0.0051", rec.CostUSD)
		}
	})

	t.Run("legacy [Usage] line", func(t *testing.T) {
		line := `2026/12/28 [Usage] skill=translate user="bypass-user" status=ok backend=llama.cpp model=eldamo-gemma prompt_tokens=1225 completion_tokens=26 total_tokens=1251 latency=1.5s cost_usd=0.000000`
		rec, ok := parseUsageLine(line)
		if !ok {
			t.Fatal("expected parseUsageLine to match legacy line")
		}
		if rec.Backend != "llama.cpp" || rec.PromptTokens != 1225 || rec.DurationMs != 1500 || !rec.OK {
			t.Errorf("unexpected legacy record: %+v", rec)
		}
	})

	t.Run("unrelated line ignored", func(t *testing.T) {
		if _, ok := parseUsageLine(`{"event":"mcp_tool_call","tool":"enquire_lexicon"}`); ok {
			t.Error("expected unrelated event to be ignored")
		}
	})
}

type fakeEvalExecutor struct {
	capture *usageLogCapture
}

func (f *fakeEvalExecutor) Execute(_ context.Context, execCtx *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		if !yield(a2a.NewSubmittedTask(execCtx, execCtx.Message), nil) {
			return
		}
		if !yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateWorking, nil), nil) {
			return
		}
		text := ""
		if execCtx.Message != nil && len(execCtx.Message.Parts) > 0 {
			text = execCtx.Message.Parts[0].Text()
		}
		if strings.Contains(text, "neologism") {
			ev1 := a2a.NewArtifactEvent(execCtx, a2a.NewTextPart("Elencalë practical"))
			ev1.Artifact.Name = "Practical Path"
			if !yield(ev1, nil) {
				return
			}
			ev2 := a2a.NewArtifactEvent(execCtx, a2a.NewTextPart("Silmelë poetic"))
			ev2.Artifact.Name = "Poetic Path"
			if !yield(ev2, nil) {
				return
			}
			if f.capture != nil {
				_, _ = f.capture.Write([]byte(`{"event":"a2a_skill_completed","skill":"neologism","ok":true,"backend":"vertex-gemini","model":"gemini-helium","prompt_tokens":2000,"completion_tokens":800,"thought_tokens":600,"total_tokens":3400,"duration_ms":11200,"cost_usd":0.0135}` + "\n"))
			}
			yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
			return
		}
		ev := a2a.NewArtifactEvent(execCtx, a2a.NewTextPart("Elen síla"))
		if !yield(ev, nil) {
			return
		}
		if f.capture != nil {
			_, _ = f.capture.Write([]byte(`{"event":"a2a_skill_completed","skill":"translate","ok":true,"backend":"vertex-gemini","model":"gemini-helium","prompt_tokens":1000,"completion_tokens":250,"thought_tokens":0,"total_tokens":1250,"duration_ms":1900,"cost_usd":0.003375}` + "\n"))
		}
		yield(a2a.NewStatusUpdateEvent(execCtx, a2a.TaskStateCompleted, nil), nil)
	}
}

func (*fakeEvalExecutor) Cancel(_ context.Context, _ *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {}
}

func TestEvaluateServer_EndToEndAndMarkdown(t *testing.T) {
	capture := newUsageLogCapture()
	a2aHandler := a2asrv.NewJSONRPCHandler(a2asrv.NewHandler(&fakeEvalExecutor{capture: capture}))

	var gotAuth string
	mux := http.NewServeMux()
	mux.HandleFunc("/a2a", func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		a2aHandler.ServeHTTP(w, r)
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	prompts := []PromptCase{
		{ID: "t1", Skill: "translate", Text: "translate to quenya: a star shines"},
		{ID: "n1", Skill: "neologism", Text: "neologism starlight quenya"},
	}

	results, err := evaluateServer(context.Background(), evalRunOptions{
		URL:          ts.URL,
		Token:        "test-bearer-token",
		Label:        "gemini-helium (AUTO)",
		ModelHint:    "gemini-helium",
		ThinkingHint: "AUTO",
		Timeout:      10 * time.Second,
		LogCapture:   capture,
	}, prompts)
	if err != nil {
		t.Fatalf("evaluateServer error: %v", err)
	}
	if gotAuth != "Bearer test-bearer-token" {
		t.Errorf("Authorization header = %q, want %q", gotAuth, "Bearer test-bearer-token")
	}
	if len(results) != 2 {
		t.Fatalf("len(results) = %d, want 2", len(results))
	}

	if !results[0].OK || results[0].PromptTokens != 1000 || results[0].ThoughtTokens != 0 {
		t.Errorf("translate result = %+v", results[0])
	}
	if !results[1].OK || !results[1].HasTwoPaths || results[1].ThoughtTokens != 600 || len(results[1].Artifacts) != 2 {
		t.Errorf("neologism result = %+v", results[1])
	}

	summary := FormatSummaryMarkdown(results)
	for _, want := range []string{"`gemini-helium (AUTO)`", "2/2", "1.9 s", "11.2 s", "1/1", "$0.01688"} {
		if !strings.Contains(summary, want) {
			t.Errorf("FormatSummaryMarkdown missing %q:\n%s", want, summary)
		}
	}

	detail := FormatDetailMarkdown("2026-12-28", results)
	for _, want := range []string{"2026-12-28", "`t1`", "`n1`", "ok (2-path)", "600"} {
		if !strings.Contains(detail, want) {
			t.Errorf("FormatDetailMarkdown missing %q:\n%s", want, detail)
		}
	}
}
