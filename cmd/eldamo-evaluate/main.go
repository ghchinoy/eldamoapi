package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const defaultMatrix = "gemini-3.5-flash-lite,gemini-4-hydrogen:MINIMAL,gemini-helium:AUTO"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "eldamo-evaluate: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("eldamo-evaluate", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	var (
		targetURL   string
		token       string
		tokenEnv    string
		label       string
		serverLog   string
		matrix      string
		serverBin   string
		gcpProject  string
		location    string
		promptsPath string
		skillFilter string
		timeout     time.Duration
		format      string
		outJSON     string
		listPrompts bool
	)

	fs.StringVar(&targetURL, "url", "", "Evaluate an already-running A2A server URL (e.g. https://candir.mithlond.com or http://127.0.0.1:8099)")
	fs.StringVar(&token, "token", "", "Bearer JWT for --url mode (prefer --token-env to avoid shell history exposure)")
	fs.StringVar(&tokenEnv, "token-env", "", "Environment variable name holding the Bearer JWT for --url mode")
	fs.StringVar(&label, "label", "", "Display label for --url mode rows (e.g. live-helium or tuned-mlx)")
	fs.StringVar(&serverLog, "server-log", "", "Optional server log file to correlate a2a_skill_completed usage in --url mode")
	fs.StringVar(&matrix, "matrix", "", "Comma-separated model[:thinking_level] matrix for local shoot-out (e.g. "+defaultMatrix+")")
	fs.StringVar(&serverBin, "server-bin", "", "Prebuilt eldamoapi binary for --matrix mode (builds '.' into a temp dir if unset)")
	fs.StringVar(&gcpProject, "project", os.Getenv("GCP_PROJECT"), "GCP project ID for Vertex AI in --matrix mode (default: $GCP_PROJECT)")
	fs.StringVar(&location, "location", defaultEnv("GEMINI_LOCATION", "global"), "Vertex AI location for --matrix mode (default: $GEMINI_LOCATION or global)")
	fs.StringVar(&promptsPath, "prompts", "", "Path to custom JSON prompt suite (default: embedded canonical suite)")
	fs.StringVar(&skillFilter, "skill", "", "Optional skill filter: translate or neologism")
	fs.DurationVar(&timeout, "timeout", 90*time.Second, "Per-prompt A2A request timeout")
	fs.StringVar(&format, "format", "both", "Markdown output format: summary, detail, or both")
	fs.StringVar(&outJSON, "out", "", "Optional file path to write full JSON transcript (includes FullOutput)")
	fs.BoolVar(&listPrompts, "list-prompts", false, "Print the resolved prompt suite and exit")

	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, `eldamo-evaluate — A2A model shoot-out and response comparison CLI for Candir

Usage:
  # Self-contained local Vertex AI shoot-out (spawns ephemeral AUTH_BYPASS servers):
  set -a; source .env; set +a
  go run ./cmd/eldamo-evaluate --matrix %q --out /tmp/eval.json

  # Evaluate a running local server (e.g. llama.cpp / mlx_lm.server) or live Cloud Run:
  go run ./cmd/eldamo-evaluate --url https://candir.mithlond.com --token-env MITHLOND_ACCESS_TOKEN --label live-helium

Flags:
`, defaultMatrix)
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return err
	}

	prompts, err := loadPrompts(promptsPath)
	if err != nil {
		return err
	}
	prompts = filterPrompts(prompts, skillFilter)
	if len(prompts) == 0 {
		return fmt.Errorf("no prompts match --skill=%q", skillFilter)
	}

	if listPrompts {
		for _, p := range prompts {
			fmt.Printf("%s\t[%s]\t%s\n", p.ID, p.Skill, p.Text)
		}
		return nil
	}

	if targetURL == "" && matrix == "" {
		return fmt.Errorf("specify either --matrix (local shoot-out) or --url (running A2A server); run with --help for examples")
	}
	if targetURL != "" && matrix != "" {
		return fmt.Errorf("--url and --matrix are mutually exclusive")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var results []EvalResult
	if matrix != "" {
		specs, err := ParseMatrixSpecs(matrix)
		if err != nil {
			return err
		}
		if gcpProject == "" {
			return fmt.Errorf("--project or GCP_PROJECT must be set for --matrix Vertex AI runs (hint: set -a; source .env; set +a)")
		}
		results, err = runMatrix(ctx, matrixOptions{
			ServerBin:   serverBin,
			GCPProject:  gcpProject,
			Location:    location,
			Timeout:     timeout,
			ProgressOut: os.Stderr,
		}, specs, prompts)
		if err != nil {
			return err
		}
	} else {
		resolvedToken := token
		if resolvedToken == "" && tokenEnv != "" {
			resolvedToken = strings.TrimSpace(os.Getenv(tokenEnv))
			if resolvedToken == "" {
				return fmt.Errorf("environment variable %q (--token-env) is empty", tokenEnv)
			}
		}
		runLabel := strings.TrimSpace(label)
		if runLabel == "" {
			runLabel = targetURL
		}
		_, _ = fmt.Fprintf(os.Stderr, "\n=== %s (%s) ===\n", runLabel, targetURL)
		results, err = evaluateServer(ctx, evalRunOptions{
			URL:           targetURL,
			Token:         resolvedToken,
			Label:         runLabel,
			Timeout:       timeout,
			ProgressOut:   os.Stderr,
			ServerLogPath: serverLog,
		}, prompts)
		if err != nil {
			return err
		}
	}

	today := time.Now().Format("2006-01-02")
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "summary":
		fmt.Println("\n### Summary")
		fmt.Print(FormatSummaryMarkdown(results))
	case "detail":
		fmt.Println("\n### Results Log")
		fmt.Print(FormatDetailMarkdown(today, results))
	case "both":
		fmt.Println("\n### Summary")
		fmt.Print(FormatSummaryMarkdown(results))
		fmt.Println("\n### Results Log")
		fmt.Print(FormatDetailMarkdown(today, results))
	default:
		return fmt.Errorf("unknown --format %q (expected summary, detail, or both)", format)
	}

	if outJSON != "" {
		if err := WriteJSONReport(outJSON, results); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(os.Stderr, "\nWrote full transcript to %s\n", outJSON)
	}

	return nil
}

func defaultEnv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
