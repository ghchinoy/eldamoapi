package main

import (
	"context"
	"fmt"
	"iter"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/a2aproject/a2a-go/v2/a2asrv/taskstore"
	"github.com/ghchinoy/eldamoapi/internal/skills"
	"github.com/ghchinoy/mcpkit/authutil"
	"google.golang.org/genai"
)

// a2aBasePath is the HTTP path where the A2A JSON-RPC transport is mounted.
const a2aBasePath = "/a2a"

// hasScope reports whether user holds the named scope.
// Scopes are stored in user.Attributes["scopes"] as []string by claimsInterceptor.
func hasScope(user *a2asrv.User, scope string) bool {
	if user == nil || !user.Authenticated {
		return false
	}
	scopes, _ := user.Attributes["scopes"].([]string)
	for _, s := range scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// claimsInterceptor is an a2asrv.CallInterceptor that:
//  1. Reads the verified JWT claims stashed by oauthMiddleware from the context.
//  2. Populates CallContext.User so the AgentExecutor knows who is calling.
//  3. Enforces the coarse "agent:invoke" scope gate before the executor runs.
type claimsInterceptor struct {
	a2asrv.PassthroughCallInterceptor
}

func (ci *claimsInterceptor) Before(ctx context.Context, callCtx *a2asrv.CallContext, req *a2asrv.Request) (context.Context, any, error) {
	claims, ok := ClaimsFromContext(ctx)
	if !ok {
		// oauthMiddleware always stashes claims (including the AUTH_BYPASS path).
		// If they're missing, something is wired incorrectly — fail closed.
		return ctx, nil, fmt.Errorf("no auth claims in context; check middleware chain")
	}

	sub, _ := claims["sub"].(string)
	scopes := scopesSlice(claims)
	callCtx.User = a2asrv.NewAuthenticatedUser(sub, map[string]any{"scopes": scopes})

	if !hasScope(callCtx.User, "agent:invoke") {
		log.Printf("[A2A] Denied agent:invoke for user %q (scopes: %v)", sub, scopes)
		return ctx, nil, fmt.Errorf("insufficient scope: agent:invoke required")
	}

	log.Printf("[A2A] Authorized user %q scopes=%v", sub, scopes)
	return ctx, nil, nil
}

// ── GenAI client (package main, shared across skills via Deps) ────────────────

var (
	genaiOnce    sync.Once
	genaiClient  *genai.Client
	genaiBackend string
	genaiErr     error
)

// resolveGenAIConfig selects the Gemini Developer API (BackendGeminiAPI) when
// GEMINI_API_KEY is set, falling back to Google Cloud Vertex AI (BackendVertexAI)
// otherwise. This lets self-hosters run A2A translate/neologism skills with a
// plain GEMINI_API_KEY without provisioning GCP Vertex AI credentials.
func resolveGenAIConfig() (*genai.ClientConfig, string) {
	if apiKey := strings.TrimSpace(os.Getenv("GEMINI_API_KEY")); apiKey != "" {
		return &genai.ClientConfig{
			APIKey:  apiKey,
			Backend: genai.BackendGeminiAPI,
		}, geminiAPIBackendID
	}
	project := strings.TrimSpace(os.Getenv("GCP_PROJECT"))
	location := strings.TrimSpace(os.Getenv("GEMINI_LOCATION"))
	if location == "" {
		location = "global"
	}
	return &genai.ClientConfig{
		Project:  project,
		Location: location,
		Backend:  genai.BackendVertexAI,
	}, vertexBackendID
}

// initGenAIClient lazily initialises the shared Gemini client (either Gemini
// Developer API via GEMINI_API_KEY or Google Cloud Vertex AI via GCP_PROJECT).
func initGenAIClient() (*genai.Client, string, error) {
	genaiOnce.Do(func() {
		cfg, backend := resolveGenAIConfig()
		genaiBackend = backend
		if cfg.Backend == genai.BackendGeminiAPI {
			log.Printf("[A2A] Initializing Gemini Developer API client via GEMINI_API_KEY")
		} else {
			log.Printf("[A2A] Initializing Vertex AI client (project=%s, location=%s)", cfg.Project, cfg.Location)
		}
		genaiClient, genaiErr = genai.NewClient(context.Background(), cfg)
		if genaiErr != nil {
			log.Printf("[A2A] Failed to create %s client: %v", backend, genaiErr)
		}
	})
	return genaiClient, genaiBackend, genaiErr
}

// ── skills.LLMClient adapter for Gemini (Vertex AI or Gemini Developer API) ──

// vertexLLMClient adapts *genai.Client to skills.LLMClient so skill executors
// have zero direct dependency on the genai SDK. Additional backends (e.g. a
// local OpenAI-compatible client for llama.cpp / mlx_lm.server / Ollama)
// implement the same interface as thin adapters alongside this one.
type vertexLLMClient struct {
	client    *genai.Client
	backendID string
}

var _ skills.LLMClient = (*vertexLLMClient)(nil)

// Backend IDs tagging usage records produced by Gemini adapters (see
// skills.Usage.Backend) so cost/quality comparisons can distinguish Vertex AI,
// Gemini Developer API, and local llama.cpp/MLX/Ollama inference.
const (
	vertexBackendID    = "vertex-gemini"
	geminiAPIBackendID = "gemini-api"
)

// supportsThinkingLevel reports whether model is a Gemini 4 / Helium-family
// model that defaults to unconstrained reasoning unless ThinkingConfig is set.
func supportsThinkingLevel(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(m, "gemini-4") ||
		strings.Contains(m, "helium") ||
		strings.Contains(m, "hydrogen") ||
		strings.Contains(m, "neon")
}

func parseThinkingLevel(raw string) (genai.ThinkingLevel, bool) {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "MINIMAL":
		return genai.ThinkingLevelMinimal, true
	case "LOW":
		return genai.ThinkingLevelLow, true
	case "MEDIUM":
		return genai.ThinkingLevelMedium, true
	case "HIGH":
		return genai.ThinkingLevelHigh, true
	case "XHIGH":
		return genai.ThinkingLevelXhigh, true
	default:
		return "", false
	}
}

// resolveThinkingLevel picks the genai.ThinkingLevel for a Vertex AI call:
//  1. Explicit GEMINI_THINKING_LEVEL env override ("NONE"/"UNSPECIFIED" disables;
//     "MINIMAL"/"LOW"/"MEDIUM"/"HIGH" forces that level on any model).
//  2. Per-skill context hint (skills.ThinkingLevelFromContext: MINIMAL for
//     translate, LOW for neologism) for Gemini 4 / Helium models.
func resolveThinkingLevel(ctx context.Context, model string) (genai.ThinkingLevel, bool) {
	if envOverride := strings.TrimSpace(os.Getenv("GEMINI_THINKING_LEVEL")); envOverride != "" {
		upper := strings.ToUpper(envOverride)
		if upper == "NONE" || upper == "UNSPECIFIED" || upper == "DEFAULT" {
			return "", false
		}
		return parseThinkingLevel(upper)
	}
	if !supportsThinkingLevel(model) {
		return "", false
	}
	if hint := skills.ThinkingLevelFromContext(ctx); hint != "" {
		return parseThinkingLevel(hint)
	}
	return genai.ThinkingLevelMinimal, true
}

func (v *vertexLLMClient) GenerateContentStream(ctx context.Context, model, systemInstruction, prompt string) iter.Seq2[skills.GenChunk, error] {
	config := &genai.GenerateContentConfig{
		SystemInstruction: &genai.Content{
			Parts: []*genai.Part{{Text: systemInstruction}},
		},
	}
	if level, ok := resolveThinkingLevel(ctx, model); ok {
		config.ThinkingConfig = &genai.ThinkingConfig{
			ThinkingLevel: level,
		}
	}
	return func(yield func(skills.GenChunk, error) bool) {
		var usage *skills.Usage
		for resp, err := range v.client.Models.GenerateContentStream(ctx, model, genai.Text(prompt), config) {
			if err != nil {
				yield(skills.GenChunk{}, err)
				return
			}
			if resp.UsageMetadata != nil {
				backend := v.backendID
				if backend == "" {
					backend = vertexBackendID
				}
				usage = &skills.Usage{
					Backend:          backend,
					Model:            model,
					PromptTokens:     int(resp.UsageMetadata.PromptTokenCount),
					CompletionTokens: int(resp.UsageMetadata.CandidatesTokenCount),
					ThoughtTokens:    int(resp.UsageMetadata.ThoughtsTokenCount),
					TotalTokens:      int(resp.UsageMetadata.TotalTokenCount),
				}
			}
			if !yield(skills.GenChunk{Text: resp.Text()}, nil) {
				return
			}
		}
		if usage != nil {
			yield(skills.GenChunk{Usage: usage}, nil)
		}
	}
}

// translateEnabled reports whether a Gemini LLM backend is configured (either
// Vertex AI via GEMINI_TRANSLATE_MODEL or Gemini Developer API via GEMINI_API_KEY).
func translateEnabled() bool {
	return strings.TrimSpace(os.Getenv("GEMINI_TRANSLATE_MODEL")) != "" ||
		strings.TrimSpace(os.Getenv("GEMINI_API_KEY")) != ""
}

// translateModelName returns the configured Gemini model name.
func translateModelName() string {
	if m := os.Getenv("GEMINI_TRANSLATE_MODEL"); m != "" {
		return m
	}
	return "gemini-helium"
}

// buildDeps constructs the skills.Deps for the current process configuration.
// If translate/neologism are disabled (no backend env var), Deps.LLM is nil
// and those skills self-hide.
//
// Backend precedence: LOCAL_LLM_BASE_URL, when set, takes precedence over
// GEMINI_TRANSLATE_MODEL. This lets a developer point at a local
// llama-server/mlx_lm.server without needing to unset their Vertex AI
// config — useful for quickly comparing local Gemma 4 (GGUF via llama.cpp,
// or MLX via mlx_lm.server) against the hosted Gemini path.
func buildDeps() *skills.Deps {
	d := &skills.Deps{
		Index:       lexiconIndex,
		TranslateMD: skillMarkdown("tolkien-translation"),
		NeologismMD: skillMarkdown("neologism-builder"),
	}
	switch {
	case localLLMEnabled():
		d.ModelName = localLLMModelName()
		d.LLM = newLocalLLMClient(localLLMBaseURL(), localLLMRuntime(), localLLMMaxTokens()).withAPIKey(localLLMAPIKey())
		log.Printf("[A2A] Using local OpenAI-compatible LLM backend (base_url=%s, runtime=%s, model=%s, max_tokens=%d, auth=%v)",
			localLLMBaseURL(), localLLMRuntime(), d.ModelName, localLLMMaxTokens(), localLLMAPIKey() != "")
	case translateEnabled():
		d.ModelName = translateModelName()
		client, backend, err := initGenAIClient()
		if err != nil {
			log.Printf("[A2A] Gemini client (%s) unavailable; LLM skills disabled: %v", backend, err)
		} else {
			d.LLM = &vertexLLMClient{client: client, backendID: backend}
		}
	}
	return d
}

// llmBackendEnabled reports whether any LLM backend — local OpenAI-compatible
// (llama.cpp/mlx_lm.server) or Vertex AI Gemini — is configured. Used to gate
// translate/neologism visibility on the AgentCard independent of which
// specific backend buildDeps ends up selecting.
func llmBackendEnabled() bool {
	return localLLMEnabled() || translateEnabled()
}

// ── Executor ──────────────────────────────────────────────────────────────────

// eldamoAgentExecutor dispatches to skill executors via injected Deps.
// Routing order matters: neologism/translate have specific prefixes and must
// be checked before name-generate which fires on any language keyword.
type eldamoAgentExecutor struct {
	deps *skills.Deps
}

var _ a2asrv.AgentExecutor = (*eldamoAgentExecutor)(nil)

// extractExplicitSkillID inspects incoming A2A message metadata for an explicit
// skill selector ("skill_id", "skillId", or "skill") so clients such as a2acli
// or Agent Workbench can target skills directly without rigid text prefixes.
func extractExplicitSkillID(msg *a2a.Message) string {
	if msg == nil || len(msg.Metadata) == 0 {
		return ""
	}
	for _, key := range []string{"skill_id", "skillId", "skill"} {
		if raw, ok := msg.Metadata[key].(string); ok {
			if norm := strings.ToLower(strings.TrimSpace(raw)); norm != "" {
				return norm
			}
		}
	}
	return ""
}

func (e *eldamoAgentExecutor) Execute(ctx context.Context, execCtx *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	switch extractExplicitSkillID(execCtx.Message) {
	case "neologism":
		if !e.deps.LLMEnabled() {
			return scopeRejection("")
		}
		if !hasScope(execCtx.User, "skill:neologism") {
			return scopeRejection("skill:neologism")
		}
		return skills.RunNeologism(ctx, execCtx, e.deps)
	case "translate":
		if !e.deps.LLMEnabled() {
			return scopeRejection("")
		}
		if !hasScope(execCtx.User, "skill:translate") {
			return scopeRejection("skill:translate")
		}
		return skills.RunTranslate(ctx, execCtx, e.deps)
	case "name-generate", "name":
		if !hasScope(execCtx.User, "skill:name-generate") {
			return scopeRejection("skill:name-generate")
		}
		return skills.RunNameGenerate(ctx, execCtx, e.deps)
	case "echo":
		return runEcho(ctx, execCtx)
	}

	if skills.IsNeologismRequest(execCtx.Message) {
		if !e.deps.LLMEnabled() {
			return scopeRejection("")
		}
		if !hasScope(execCtx.User, "skill:neologism") {
			return scopeRejection("skill:neologism")
		}
		return skills.RunNeologism(ctx, execCtx, e.deps)
	}
	if skills.IsTranslateRequest(execCtx.Message) {
		if !e.deps.LLMEnabled() {
			return scopeRejection("")
		}
		if !hasScope(execCtx.User, "skill:translate") {
			return scopeRejection("skill:translate")
		}
		return skills.RunTranslate(ctx, execCtx, e.deps)
	}
	if skills.IsNameRequest(execCtx.Message) {
		if !hasScope(execCtx.User, "skill:name-generate") {
			return scopeRejection("skill:name-generate")
		}
		return skills.RunNameGenerate(ctx, execCtx, e.deps)
	}
	return runEcho(ctx, execCtx)
}

// scopeRejection returns an executor func that yields a plain rejection Message.
// Using a bare *Message (no task registration) keeps the response simple and
// avoids the task state-machine complexity for client-rejected calls.
func scopeRejection(scope string) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		var text string
		if scope == "" {
			text = "This skill is not currently available on this server."
		} else {
			text = fmt.Sprintf("Insufficient scope: %s is required for this skill.", scope)
		}
		yield(a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart(text)), nil)
	}
}

func (*eldamoAgentExecutor) Cancel(_ context.Context, _ *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {}
}

// runEcho is the fallback executor: echoes the inbound text back.
func runEcho(_ context.Context, execCtx *a2asrv.ExecutorContext) iter.Seq2[a2a.Event, error] {
	return func(yield func(a2a.Event, error) bool) {
		user := "unknown"
		if execCtx.User != nil {
			user = execCtx.User.Name
		}
		var b strings.Builder
		if execCtx.Message != nil {
			for _, p := range execCtx.Message.Parts {
				if t := p.Text(); t != "" {
					b.WriteString(t)
				}
			}
		}
		text := strings.TrimSpace(b.String())
		if text == "" {
			text = "(empty message)"
		}
		log.Printf("[A2A] echo user=%q text=%q", user, text)
		reply := a2a.NewMessage(a2a.MessageRoleAgent, a2a.NewTextPart("Echo from Eldamo: "+text))
		yield(reply, nil)
	}
}

// mithlondOAuthSchemeName is the key used for the OAuth2 security scheme in the
// AgentCard. Clients discover authorize/token endpoints and required scopes from it.
const mithlondOAuthSchemeName a2a.SecuritySchemeName = "mithlond-oauth"

// allScopes is the canonical scope vocabulary for this server.
// Populated once here so the AgentCard and eldamo-admin stay in sync.
var allScopes = map[string]string{
	"lexicon:read":        "Search and read the Eldamo Tolkien lexicon",
	"audio:generate":      "Synthesize Elvish pronunciation audio via the TTS proxy",
	"agent:invoke":        "Send messages to the Eldamo A2A agent",
	"skill:name-generate": "Use the Elvish name-generation skill",
	"skill:translate":     "Use the Elvish translation skill",
	"skill:neologism":     "Use the Elvish neologism-builder skill",
}

const agentCardVersion = eldamoServerVersion

// buildAgentCard constructs the public AgentCard for the given absolute base URL
// (e.g. "https://host"). The JSON-RPC interface URL and the OAuth token endpoint
// are both derived from the base URL; the authorize endpoint lives on the
// Firebase-hosted consent SPA and is always the same fixed URL.
func buildAgentCard(baseURL string) *a2a.AgentCard {
	return &a2a.AgentCard{
		Name:        "Eldamo Elvish Agent",
		Description: "Agentic access to Paul Strack's Eldamo Tolkien-language lexicon. Skills: Quenya/Sindarin name generation (deterministic, lexicon-grounded), morphologically-guided translation (LLM-backed, streaming), and dual-path neologism construction with phonotactic scoring (LLM-backed, two artifacts).",
		Version:     agentCardVersion,
		SupportedInterfaces: []*a2a.AgentInterface{
			a2a.NewAgentInterface(baseURL+a2aBasePath, a2a.TransportProtocolJSONRPC),
		},
		DefaultInputModes:  []string{"text"},
		DefaultOutputModes: []string{"text"},
		Capabilities:       a2a.AgentCapabilities{Streaming: true, ExtendedAgentCard: true},

		// SecuritySchemes declares *how* to authenticate.
		// Clients read this to discover the OAuth endpoints and available scopes.
		SecuritySchemes: a2a.NamedSecuritySchemes{
			mithlondOAuthSchemeName: a2a.OAuth2SecurityScheme{
				Flows: a2a.AuthorizationCodeOAuthFlow{
					// Consent SPA — lives on Firebase Hosting, not Cloud Run.
					AuthorizationURL: "https://www.mithlond.com/mcp-auth",
					// Token endpoint — same host as this agent.
					TokenURL:     baseURL + "/api/oauth/token",
					PKCERequired: true,
					Scopes:       allScopes,
				},
			},
		},

		// SecurityRequirements declares *which* scheme+scopes are required for
		// every call to this agent. agent:invoke is the coarse gate enforced by
		// claimsInterceptor; per-skill gates are declared on each AgentSkill below.
		SecurityRequirements: a2a.SecurityRequirementsOptions{
			{mithlondOAuthSchemeName: {"agent:invoke"}},
		},

		Skills: buildSkillList(),
	}
}

// buildSkillList assembles the AgentCard skills slice. The translate and
// neologism skills are included only when an LLM backend is configured
// (GEMINI_TRANSLATE_MODEL or LOCAL_LLM_BASE_URL); otherwise they self-hide,
// matching the ELVISH_TTS_URL / render_elvish_audio conditional pattern.
func buildSkillList() []a2a.AgentSkill {
	skills := []a2a.AgentSkill{
		{
			ID:          "name-generate",
			Name:        "Elvish Name Generator",
			Description: "Generates grammatically authentic Quenya or Sindarin names by searching the Eldamo lexicon for roots matching concept keywords and applying historical compounding rules.",
			Tags:        []string{"linguistics", "names", "quenya", "sindarin", "tolkien"},
			Examples: []string{
				"name star silver quenya",
				"name grey flame sindarin",
				"name ocean wisdom feminine sindarin",
				"name strong mountain masculine quenya",
			},
			SecurityRequirements: a2a.SecurityRequirementsOptions{
				{mithlondOAuthSchemeName: {"agent:invoke", "skill:name-generate"}},
			},
		},
	}
	if llmBackendEnabled() {
		skills = append(skills, a2a.AgentSkill{
			ID:          "neologism",
			Name:        "Elvish Neologism Builder",
			Description: "Constructs new Elvish words for modern concepts using two stylistic paths (Practical and Poetic), the Anchorage Protocol, phonotactic constraints, and a 100-point scoring matrix.",
			Tags:        []string{"linguistics", "neologism", "quenya", "sindarin", "tolkien"},
			Examples: []string{
				"neologism hover-board quenya",
				"coin a word for artificial intelligence sindarin",
				"invent: blockchain in quenya",
			},
			SecurityRequirements: a2a.SecurityRequirementsOptions{
				{mithlondOAuthSchemeName: {"agent:invoke", "skill:neologism"}},
			},
		})
		skills = append(skills, a2a.AgentSkill{
			ID:          "translate",
			Name:        "Elvish Translator",
			Description: "Translates English text into Quenya or Sindarin, applying correct morphology, case endings, and consonant mutations. LLM-backed (Vertex AI Gemini or a local llama.cpp/mlx_lm.server Gemma model) with Eldamo lexicon context.",
			Tags:        []string{"linguistics", "translation", "quenya", "sindarin", "tolkien"},
			Examples: []string{
				"translate farewell my friend to quenya",
				"translate to sindarin: the grey havens",
				"translate a star shines on the hour of our meeting to quenya",
			},
			SecurityRequirements: a2a.SecurityRequirementsOptions{
				{mithlondOAuthSchemeName: {"agent:invoke", "skill:translate"}},
			},
		})
	}
	skills = append(skills, a2a.AgentSkill{
		ID:          "echo",
		Name:        "Echo",
		Description: "Diagnostic: echoes the supplied text back. Requires only agent:invoke.",
		Tags:        []string{"diagnostic"},
		Examples:    []string{"hello", "Namarie"},
	})
	return skills
}

// buildExtendedAgentCard returns the richer AgentCard served to authenticated
// callers via the A2A GetExtendedAgentCard RPC. Differences from the public card:
//
//   - All four skills are always listed (translate and neologism included
//     regardless of LLM backend configuration, annotated when unavailable).
//   - Richer per-skill descriptions with concrete input examples.
//   - Provider and documentation URL populated.
func buildExtendedAgentCard(baseURL string) *a2a.AgentCard {
	llmAvailable := llmBackendEnabled()

	translateDesc := "Translates English text into Quenya or Sindarin using an LLM backend (Vertex AI Gemini, or a local llama.cpp/mlx_lm.server Gemma model), applying morphology, case endings, and consonant mutations. Phase 1 fetches Eldamo lexicon roots for grounded vocabulary."
	neologismDesc := "Constructs new Elvish words for modern concepts. Runs the Anchorage Protocol (GetRootAnchors) then generates two named artifacts: a Practical (functional) path and a Poetic (metaphorical) path, each with a 100-point phonotactic score."
	if !llmAvailable {
		translateDesc += " [No LLM backend configured (GEMINI_TRANSLATE_MODEL or LOCAL_LLM_BASE_URL) — skill unavailable on this instance]"
		neologismDesc += " [No LLM backend configured (GEMINI_TRANSLATE_MODEL or LOCAL_LLM_BASE_URL) — skill unavailable on this instance]"
	}

	return &a2a.AgentCard{
		Name:        "Eldamo Elvish Agent",
		Description: "Agentic access to Paul Strack's Eldamo Tolkien-language lexicon. Skills: Quenya/Sindarin name generation (deterministic, lexicon-grounded), morphologically-guided translation (LLM-backed, streaming), and dual-path neologism construction with phonotactic scoring (LLM-backed, two artifacts).",
		Version:     agentCardVersion,
		Provider: &a2a.AgentProvider{
			Org: "Mithlond",
			URL: "https://www.mithlond.com",
		},
		DocumentationURL: "https://candir.mithlond.com/.well-known/agent-card.json",
		SupportedInterfaces: []*a2a.AgentInterface{
			a2a.NewAgentInterface(baseURL+a2aBasePath, a2a.TransportProtocolJSONRPC),
		},
		DefaultInputModes:  []string{"text"},
		DefaultOutputModes: []string{"text"},
		Capabilities:       a2a.AgentCapabilities{Streaming: true, ExtendedAgentCard: true},
		SecuritySchemes: a2a.NamedSecuritySchemes{
			mithlondOAuthSchemeName: a2a.OAuth2SecurityScheme{
				Flows: a2a.AuthorizationCodeOAuthFlow{
					AuthorizationURL: "https://www.mithlond.com/mcp-auth",
					TokenURL:         baseURL + "/api/oauth/token",
					PKCERequired:     true,
					Scopes:           allScopes,
				},
			},
		},
		SecurityRequirements: a2a.SecurityRequirementsOptions{
			{mithlondOAuthSchemeName: {"agent:invoke"}},
		},
		Skills: []a2a.AgentSkill{
			{
				ID:   "name-generate",
				Name: "Elvish Name Generator",
				Description: "Generates grammatically authentic Quenya or Sindarin names. " +
					"Searches the Eldamo lexicon for roots matching concept keywords, applies " +
					"vowel elision and consonant assimilation rules, and appends an " +
					"attested suffix (-ndil, -wen, -on, -iel). Fully deterministic; no LLM.",
				Tags: []string{"linguistics", "names", "quenya", "sindarin", "tolkien"},
				Examples: []string{
					"name star silver quenya",
					"name grey flame sindarin",
					"name ocean wisdom feminine sindarin",
					"name strong mountain masculine quenya",
				},
				SecurityRequirements: a2a.SecurityRequirementsOptions{
					{mithlondOAuthSchemeName: {"agent:invoke", "skill:name-generate"}},
				},
			},
			{
				ID:          "translate",
				Name:        "Elvish Translator",
				Description: translateDesc,
				Tags:        []string{"linguistics", "translation", "quenya", "sindarin", "tolkien"},
				Examples: []string{
					"translate farewell my friend to quenya",
					"translate to sindarin: the grey havens",
					"translate a star shines on the hour of our meeting to quenya",
				},
				SecurityRequirements: a2a.SecurityRequirementsOptions{
					{mithlondOAuthSchemeName: {"agent:invoke", "skill:translate"}},
				},
			},
			{
				ID:          "neologism",
				Name:        "Elvish Neologism Builder",
				Description: neologismDesc,
				Tags:        []string{"linguistics", "neologism", "quenya", "sindarin", "tolkien"},
				Examples: []string{
					"neologism hover-board quenya",
					"coin a word for artificial intelligence sindarin",
					"invent: blockchain in quenya",
				},
				SecurityRequirements: a2a.SecurityRequirementsOptions{
					{mithlondOAuthSchemeName: {"agent:invoke", "skill:neologism"}},
				},
			},
			{
				ID:          "echo",
				Name:        "Echo",
				Description: "Diagnostic fallback: echoes the supplied text. Stateless — creates no task document, returns no Task ID. Use for connectivity checks only.",
				Tags:        []string{"diagnostic"},
				Examples:    []string{"hello", "Namarie"},
			},
		},
	}
}

// extendedCardProducer implements a2asrv.ExtendedAgentCardProducer.
// It reads the baseURL from the request context (stashed by oauthMiddleware)
// so the extended card's supportedInterfaces URL is always correct.
type extendedCardProducer struct{}

func (e *extendedCardProducer) ExtendedCard(ctx context.Context, _ *a2a.GetExtendedAgentCardRequest) (*a2a.AgentCard, error) {
	baseURL := BaseURLFromContext(ctx)
	if baseURL == "" {
		// Fallback for contexts where the URL wasn't stashed (shouldn't happen
		// in normal operation behind oauthMiddleware).
		baseURL = "https://candir.mithlond.com"
	}
	return buildExtendedAgentCard(baseURL), nil
}

// requestBaseURL derives the public scheme://host for the current request via
// mcpkit/authutil.RequestBaseURLWithProxyHops, honoring X-Forwarded-Host/Proto
// only when TRUSTED_PROXY_HOPS > 0 and defaulting non-loopback hosts to https
// when PUBLIC_BASE_URL is unset (preserving Cloud Run & httptest behavior).
// Any derived host containing quotes, whitespace, or control characters is
// rejected to prevent header/metadata injection.
func requestBaseURL(r *http.Request) string {
	publicBaseURL := os.Getenv("PUBLIC_BASE_URL")
	base := authutil.RequestBaseURLWithProxyHops(r, publicBaseURL, trustedProxyHops)
	if strings.ContainsAny(base, "\"' \t\r\n\\") {
		// Fall back to sanitized r.Host without proxy headers.
		base = authutil.RequestBaseURLWithProxyHops(r, "", 0)
	}
	if strings.HasPrefix(base, "http://") && strings.TrimSpace(publicBaseURL) == "" {
		host := strings.TrimPrefix(base, "http://")
		if !strings.HasPrefix(host, "localhost:") && !strings.HasPrefix(host, "127.0.0.1:") &&
			host != "localhost" && host != "127.0.0.1" && !strings.HasPrefix(host, "[::1]") {
			base = "https://" + host
		}
	}
	return base
}

// handleAgentCard serves the public, unauthenticated A2A AgentCard at the
// well-known path. The card itself is public discovery metadata; the protocol
// endpoint it points to is protected by oauthMiddleware.
func handleAgentCard(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	card := buildAgentCard(requestBaseURL(r))
	a2asrv.NewStaticAgentCardHandler(card).ServeHTTP(w, r)
}

// newA2AHandler builds the transport-agnostic A2A request handler and wraps it
// in the JSON-RPC HTTP transport binding. Returned as a plain http.Handler so it
// can be mounted on the shared mux behind the existing oauthMiddleware.
//
// Task store selection:
//   - When firestoreClient is available (Cloud Run or local with Firebase
//     credentials), tasks are persisted in Firestore (a2a_tasks collection).
//     This enables get_task / subscribe / list_tasks to work across
//     Cloud Run instances and restarts.
//   - When firestoreClient is nil (AUTH_BYPASS local dev without credentials),
//     falls back to the in-memory store, which is correct for single-process
//     testing but loses tasks on restart.
func newA2AHandler() http.Handler {
	var store taskstore.Store
	if firestoreClient != nil {
		store = NewFirestoreTaskStore(firestoreClient, a2asrv.NewTaskStoreAuthenticator())
		log.Println("[A2A] Using Firestore task store (a2a_tasks collection)")
	} else {
		store = taskstore.NewInMemory(&taskstore.InMemoryStoreConfig{
			Authenticator: a2asrv.NewTaskStoreAuthenticator(),
		})
		log.Println("[A2A] Using in-memory task store with per-user isolation (no Firestore client)")
	}

	requestHandler := a2asrv.NewHandler(
		&eldamoAgentExecutor{deps: buildDeps()},
		a2asrv.WithCallInterceptors(&claimsInterceptor{}),
		a2asrv.WithTaskStore(store),
		a2asrv.WithExtendedAgentCardProducer(&extendedCardProducer{}),
	)
	return a2asrv.NewJSONRPCHandler(requestHandler)
}
