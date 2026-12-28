package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
)

// MatrixSpec defines one (model, thinking_level) configuration in --matrix mode.
type MatrixSpec struct {
	Label         string
	Model         string
	ThinkingLevel string // "", "AUTO" (per-skill default), "MINIMAL", "LOW", "MEDIUM", "HIGH", "NONE"
}

// ParseMatrixSpecs parses a comma-separated list of model[:thinking_level] specs.
// Examples:
//   - "gemini-3.5-flash-lite"           -> server default (no ThinkingConfig)
//   - "gemini-helium:AUTO"              -> server per-skill default (MINIMAL/LOW)
//   - "gemini-helium:LOW"               -> forced GEMINI_THINKING_LEVEL=LOW
//   - "gemini-4-hydrogen:MINIMAL"       -> forced GEMINI_THINKING_LEVEL=MINIMAL
func ParseMatrixSpecs(raw string) ([]MatrixSpec, error) {
	parts := strings.Split(raw, ",")
	specs := make([]MatrixSpec, 0, len(parts))
	for _, p := range parts {
		item := strings.TrimSpace(p)
		if item == "" {
			continue
		}
		model, level, hasColon := strings.Cut(item, ":")
		model = strings.TrimSpace(model)
		level = strings.ToUpper(strings.TrimSpace(level))
		if model == "" {
			return nil, fmt.Errorf("invalid matrix spec %q: missing model name", item)
		}
		if hasColon && level == "" {
			return nil, fmt.Errorf("invalid matrix spec %q: empty thinking level after ':'", item)
		}
		label := fmt.Sprintf("%s (default)", model)
		if level != "" {
			label = fmt.Sprintf("%s (%s)", model, level)
		}
		specs = append(specs, MatrixSpec{
			Label:         label,
			Model:         model,
			ThinkingLevel: level,
		})
	}
	if len(specs) == 0 {
		return nil, fmt.Errorf("no valid entries in --matrix %q", raw)
	}
	return specs, nil
}

// EvalResult records the outcome, timing, tokens, and cost of one prompt run.
type EvalResult struct {
	Label            string   `json:"label"`
	Backend          string   `json:"backend,omitempty"`
	Model            string   `json:"model,omitempty"`
	ThinkingLevel    string   `json:"thinking_level,omitempty"`
	PromptID         string   `json:"prompt_id"`
	Skill            string   `json:"skill"`
	PromptText       string   `json:"prompt_text"`
	DurationMs       int64    `json:"duration_ms"`
	PromptTokens     int      `json:"prompt_tokens"`
	CompletionTokens int      `json:"completion_tokens"`
	ThoughtTokens    int      `json:"thought_tokens"`
	TotalTokens      int      `json:"total_tokens"`
	CostUSD          float64  `json:"cost_usd"`
	Artifacts        []string `json:"artifacts,omitempty"`
	HasTwoPaths      bool     `json:"has_two_paths"`
	OK               bool     `json:"ok"`
	Error            string   `json:"error,omitempty"`
	OutputPreview    string   `json:"output_preview,omitempty"`
	FullOutput       string   `json:"full_output,omitempty"`
}

// bearerTransport attaches an Authorization: Bearer header to outgoing HTTP
// requests when token is non-empty.
type bearerTransport struct {
	base  http.RoundTripper
	token string
}

func (t *bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if t.token != "" {
		clone.Header.Set("Authorization", "Bearer "+t.token)
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func normalizeA2AEndpoint(rawURL string) string {
	u := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	if strings.HasSuffix(u, "/a2a") {
		return u
	}
	return u + "/a2a"
}

func newA2AEvalClient(ctx context.Context, rawURL, token string, timeout time.Duration) (*a2aclient.Client, error) {
	httpClient := &http.Client{
		Timeout: timeout,
		Transport: &bearerTransport{
			base:  http.DefaultTransport,
			token: token,
		},
	}
	endpoint := normalizeA2AEndpoint(rawURL)
	return a2aclient.NewFromEndpoints(
		ctx,
		[]*a2a.AgentInterface{
			a2a.NewAgentInterface(endpoint, a2a.TransportProtocolJSONRPC),
		},
		a2aclient.WithJSONRPCTransport(httpClient),
	)
}

func extractResultTextAndArtifacts(res a2a.SendMessageResult) (string, []string, bool) {
	var textParts []string
	var artifactNames []string
	var hasPractical, hasPoetic bool

	switch v := res.(type) {
	case *a2a.Task:
		for _, art := range v.Artifacts {
			if art.Name != "" {
				artifactNames = append(artifactNames, art.Name)
				lower := strings.ToLower(art.Name)
				if strings.Contains(lower, "practical") {
					hasPractical = true
				}
				if strings.Contains(lower, "poetic") {
					hasPoetic = true
				}
			}
			var artText strings.Builder
			for _, p := range art.Parts {
				if t := p.Text(); t != "" {
					artText.WriteString(t)
				}
			}
			if artText.Len() > 0 {
				if art.Name != "" {
					textParts = append(textParts, fmt.Sprintf("## %s\n%s", art.Name, artText.String()))
				} else {
					textParts = append(textParts, artText.String())
				}
			}
		}
		if len(textParts) == 0 && v.Status.Message != nil {
			for _, p := range v.Status.Message.Parts {
				if t := p.Text(); t != "" {
					textParts = append(textParts, t)
				}
			}
		}
	case *a2a.Message:
		for _, p := range v.Parts {
			if t := p.Text(); t != "" {
				textParts = append(textParts, t)
			}
		}
	}

	full := strings.TrimSpace(strings.Join(textParts, "\n\n"))
	return full, artifactNames, hasPractical && hasPoetic
}

func previewText(s string, maxRunes int) string {
	flat := strings.Join(strings.Fields(s), " ")
	r := []rune(flat)
	if len(r) <= maxRunes {
		return flat
	}
	return string(r[:maxRunes]) + "..."
}

type evalRunOptions struct {
	URL           string
	Token         string
	Label         string
	ModelHint     string
	ThinkingHint  string
	Timeout       time.Duration
	LogCapture    *usageLogCapture
	ProgressOut   io.Writer
	ServerLogPath string
}

// evaluateServer executes every PromptCase against an A2A server and returns
// per-prompt EvalResults correlated with usage records when available.
func evaluateServer(ctx context.Context, opts evalRunOptions, prompts []PromptCase) ([]EvalResult, error) {
	client, err := newA2AEvalClient(ctx, opts.URL, opts.Token, opts.Timeout)
	if err != nil {
		return nil, fmt.Errorf("create A2A client for %s: %w", opts.URL, err)
	}
	defer func() { _ = client.Destroy() }()

	var preLogCount int
	if opts.ServerLogPath != "" {
		if existing, err := parseUsageLogFile(opts.ServerLogPath); err == nil {
			preLogCount = len(existing)
		}
	}

	results := make([]EvalResult, 0, len(prompts))
	for _, pc := range prompts {
		var logStart int
		if opts.LogCapture != nil {
			logStart = opts.LogCapture.Count()
		}

		callCtx, cancel := context.WithTimeout(ctx, opts.Timeout)
		t0 := time.Now()
		resp, callErr := client.SendMessage(callCtx, &a2a.SendMessageRequest{
			Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(pc.Text)),
		})
		elapsedMs := time.Since(t0).Milliseconds()
		cancel()

		res := EvalResult{
			Label:         opts.Label,
			Model:         opts.ModelHint,
			ThinkingLevel: opts.ThinkingHint,
			PromptID:      pc.ID,
			Skill:         pc.Skill,
			PromptText:    pc.Text,
			DurationMs:    elapsedMs,
		}

		if callErr != nil {
			res.OK = false
			res.Error = callErr.Error()
		} else {
			full, artifacts, twoPaths := extractResultTextAndArtifacts(resp)
			res.FullOutput = full
			res.OutputPreview = previewText(full, 120)
			res.Artifacts = artifacts
			res.HasTwoPaths = twoPaths
			res.OK = full != ""
			if !res.OK {
				res.Error = "empty response text"
			}
		}

		if opts.LogCapture != nil {
			if usage, _, found := opts.LogCapture.WaitNext(logStart, 500*time.Millisecond); found {
				applyUsage(&res, usage)
			}
		}

		if opts.ProgressOut != nil {
			if res.OK {
				_, _ = fmt.Fprintf(opts.ProgressOut, "  [%s/%s] %5dms | in=%4d out=%4d think=%4d | $%.5f | 2path=%v\n",
					pc.ID, pc.Skill, res.DurationMs, res.PromptTokens, res.CompletionTokens, res.ThoughtTokens, res.CostUSD, res.HasTwoPaths)
			} else {
				_, _ = fmt.Fprintf(opts.ProgressOut, "  [%s/%s] ERR (%dms): %s\n", pc.ID, pc.Skill, res.DurationMs, res.Error)
			}
		}
		results = append(results, res)
	}

	// In --url --server-log mode, correlate newly appended log records in order.
	if opts.ServerLogPath != "" {
		records, err := parseUsageLogFile(opts.ServerLogPath)
		if err != nil {
			return results, err
		}
		if len(records) > preLogCount {
			delta := records[preLogCount:]
			for i := 0; i < len(results) && i < len(delta); i++ {
				applyUsage(&results[i], delta[i])
			}
		}
	}

	return results, nil
}

func applyUsage(res *EvalResult, u UsageRecord) {
	if u.Backend != "" {
		res.Backend = u.Backend
	}
	if u.Model != "" {
		res.Model = u.Model
	}
	res.PromptTokens = u.PromptTokens
	res.CompletionTokens = u.CompletionTokens
	res.ThoughtTokens = u.ThoughtTokens
	res.TotalTokens = u.TotalTokens
	res.CostUSD = u.CostUSD
	if u.DurationMs > 0 {
		res.DurationMs = u.DurationMs
	}
	if !u.OK && res.Error == "" && u.Error != "" {
		res.Error = u.Error
	}
}

type matrixOptions struct {
	ServerBin   string
	GCPProject  string
	Location    string
	Timeout     time.Duration
	ProgressOut io.Writer
}

func allocateFreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func buildEphemeralServer(ctx context.Context, out io.Writer) (string, func(), error) {
	tmpDir, err := os.MkdirTemp("", "eldamo-evaluate-*")
	if err != nil {
		return "", nil, fmt.Errorf("create temp build dir: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(tmpDir) }
	binPath := filepath.Join(tmpDir, "eldamoapi")
	if out != nil {
		_, _ = fmt.Fprintf(out, "Building local eldamoapi binary into %s...\n", binPath)
	}
	cmd := exec.CommandContext(ctx, "go", "build", "-o", binPath, ".")
	if output, err := cmd.CombinedOutput(); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("go build .: %w\n%s", err, string(output))
	}
	return binPath, cleanup, nil
}

func waitForServerReady(ctx context.Context, baseURL string, capture *usageLogCapture) error {
	healthURL := baseURL + "/.well-known/agent-card.json"
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(15 * time.Second)

	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, healthURL, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("eldamoapi did not become ready at %s within 15s\nRecent server logs:\n%s",
		healthURL, capture.RecentLines())
}

func runMatrix(ctx context.Context, opts matrixOptions, specs []MatrixSpec, prompts []PromptCase) ([]EvalResult, error) {
	binPath := opts.ServerBin
	if binPath == "" {
		var cleanup func()
		var err error
		binPath, cleanup, err = buildEphemeralServer(ctx, opts.ProgressOut)
		if err != nil {
			return nil, err
		}
		defer cleanup()
	}

	var allResults []EvalResult
	for _, spec := range specs {
		if opts.ProgressOut != nil {
			_, _ = fmt.Fprintf(opts.ProgressOut, "\n=== %s ===\n", spec.Label)
		}
		port, err := allocateFreePort()
		if err != nil {
			return allResults, fmt.Errorf("allocate free port: %w", err)
		}
		baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
		capture := newUsageLogCapture()

		// Filter parent environment so local LLM / previous thinking overrides
		// don't leak into the matrix cell.
		env := filterEnv(os.Environ(), "LOCAL_LLM_BASE_URL", "GEMINI_THINKING_LEVEL", "GEMINI_TRANSLATE_MODEL", "GEMINI_LOCATION", "PORT", "AUTH_BYPASS")
		env = append(env,
			fmt.Sprintf("PORT=%d", port),
			"AUTH_BYPASS=true",
			"GEMINI_TRANSLATE_MODEL="+spec.Model,
			"GEMINI_LOCATION="+opts.Location,
		)
		if opts.GCPProject != "" {
			env = append(env, "GCP_PROJECT="+opts.GCPProject)
		}
		if spec.ThinkingLevel != "" && spec.ThinkingLevel != "AUTO" {
			env = append(env, "GEMINI_THINKING_LEVEL="+spec.ThinkingLevel)
		}

		srvCtx, srvCancel := context.WithCancel(ctx)
		cmd := exec.CommandContext(srvCtx, binPath)
		cmd.Env = env
		cmd.Stdout = capture
		cmd.Stderr = capture
		if err := cmd.Start(); err != nil {
			srvCancel()
			return allResults, fmt.Errorf("start eldamoapi for %s: %w", spec.Label, err)
		}

		readyErr := waitForServerReady(srvCtx, baseURL, capture)
		if readyErr != nil {
			srvCancel()
			_ = cmd.Wait()
			return allResults, fmt.Errorf("server startup for %s: %w", spec.Label, readyErr)
		}

		cellResults, evalErr := evaluateServer(ctx, evalRunOptions{
			URL:          baseURL,
			Label:        spec.Label,
			ModelHint:    spec.Model,
			ThinkingHint: spec.ThinkingLevel,
			Timeout:      opts.Timeout,
			LogCapture:   capture,
			ProgressOut:  opts.ProgressOut,
		}, prompts)

		srvCancel()
		_ = cmd.Wait()

		allResults = append(allResults, cellResults...)
		if evalErr != nil {
			return allResults, evalErr
		}
	}

	return allResults, nil
}

func filterEnv(environ []string, dropKeys ...string) []string {
	drop := make(map[string]struct{}, len(dropKeys))
	for _, k := range dropKeys {
		drop[k] = struct{}{}
	}
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, skip := drop[k]; skip {
			continue
		}
		out = append(out, kv)
	}
	return out
}
