package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ghchinoy/eldamoapi/data"
	"github.com/ghchinoy/eldamoapi/index"
	mcpskills "github.com/ghchinoy/mcpkit/skills"
	"github.com/ghchinoy/mcpkit/telemetry"
	"github.com/ghchinoy/mcpkit/transport"
	"github.com/golang-jwt/jwt/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestIntegrationServer(t *testing.T) {
	rawBytes, err := data.GetJSONL()
	if err != nil {
		t.Fatalf("Failed to decompress embedded dataset: %v", err)
	}
	lexiconIndex, err = index.NewIndex(rawBytes)
	if err != nil {
		t.Fatalf("Failed to initialize search index: %v", err)
	}

	// Create MCP server via shared initializer
	server := createMCPServer()

	// Setup multiplexed handler via mcpkit/transport
	handler := transport.NewMultiplexer(func(*http.Request) *mcp.Server { return server }, nil)

	// Spin up test server
	testMux := http.NewServeMux()
	testMux.Handle("/sse", handler)
	ts := httptest.NewServer(testMux)
	defer ts.Close()

	ctx := context.Background()

	// Connect client to server directly (unprotected during OAuth transition)
	clientTransport := &mcp.SSEClientTransport{
		Endpoint: ts.URL + "/sse",
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	cs, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("Failed to connect: %v", err)
	}
	defer func() {
		_ = cs.Close()
	}()

	// 1. Test ListTools metadata (Titles, Annotations, OutputSchema)
	toolsResult, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("Failed to list tools: %v", err)
	}
	if len(toolsResult.Tools) < 4 {
		t.Errorf("Expected at least 4 tools, got %d", len(toolsResult.Tools))
	}
	for _, tool := range toolsResult.Tools {
		if tool.Title == "" {
			t.Errorf("Tool %q missing Title", tool.Name)
		}
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("Tool %q expected ReadOnlyHint = true", tool.Name)
		}
		if tool.OutputSchema == nil {
			t.Errorf("Read tool %q expected non-nil OutputSchema", tool.Name)
		}
	}

	// 2. Test 'enquire_lexicon' tool (dual-emit: text + structured content)
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "enquire_lexicon",
		Arguments: map[string]any{"query": "star"},
	})
	if err != nil {
		t.Fatalf("Failed to call enquire_lexicon: %v", err)
	}
	if len(res.Content) == 0 {
		t.Fatal("Expected response content, got empty")
	}
	textResult := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(textResult, "Found") {
		t.Errorf("Expected response text to contain 'Found', got: %s", textResult)
	}
	if res.StructuredContent == nil {
		t.Error("Expected dual-emit StructuredContent, got nil")
	}

	// 3. Test Prompts (ListPrompts & GetPrompt)
	promptsResult, err := cs.ListPrompts(ctx, nil)
	if err != nil {
		t.Fatalf("Failed to list prompts: %v", err)
	}
	if len(promptsResult.Prompts) != 4 {
		t.Errorf("Expected 4 prompts, got %d", len(promptsResult.Prompts))
	}
	getPromptRes, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{
		Name:      "tolkien-translation",
		Arguments: map[string]string{"text": "namarie"},
	})
	if err != nil {
		t.Fatalf("Failed to get prompt 'tolkien-translation': %v", err)
	}
	if len(getPromptRes.Messages) == 0 {
		t.Fatal("Expected prompt message content, got empty")
	}
	promptText := getPromptRes.Messages[0].Content.(*mcp.TextContent).Text
	if !strings.Contains(promptText, "Text to translate: namarie") {
		t.Errorf("Expected prompt text to contain input text, got: %s", promptText)
	}

	getDiagPromptRes, err := cs.GetPrompt(ctx, &mcp.GetPromptParams{
		Name:      "etymology-diagram",
		Arguments: map[string]string{"word": "*sailindië", "language": "quenya"},
	})
	if err != nil {
		t.Fatalf("Failed to get prompt 'etymology-diagram': %v", err)
	}
	if len(getDiagPromptRes.Messages) == 0 {
		t.Fatal("Expected prompt message content for etymology-diagram, got empty")
	}
	diagPromptText := getDiagPromptRes.Messages[0].Content.(*mcp.TextContent).Text
	if !strings.Contains(diagPromptText, "get_etymology_graph") || !strings.Contains(diagPromptText, "*sailindië") {
		t.Errorf("Expected etymology-diagram prompt to reference get_etymology_graph and target word, got: %s", diagPromptText)
	}

	// 4. Test Resources (ListResources & ReadResource)
	resourcesResult, err := cs.ListResources(ctx, nil)
	if err != nil {
		t.Fatalf("Failed to list resources: %v", err)
	}
	// 2 eldamo:// static resources + 7 embedded skill:// files (5 SKILL.md + mithlond.gvpr + render.sh).
	if len(resourcesResult.Resources) != 11 {
		t.Errorf("cs.ListResources() count = %d, want 11 (2 eldamo:// + 9 skill://)", len(resourcesResult.Resources))
	}
	readCardRes, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "eldamo://agent-card"})
	if err != nil {
		t.Fatalf("Failed to read resource 'eldamo://agent-card': %v", err)
	}
	if len(readCardRes.Contents) == 0 || readCardRes.Contents[0].Text == "" {
		t.Error("Expected non-empty resource content for agent-card")
	}

	// 4. Test 'enquire_lexicon' with no results
	resNoMatches, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "enquire_lexicon",
		Arguments: map[string]any{"query": "non-existent-gobbldygook-word"},
	})
	if err != nil {
		t.Fatalf("Failed to call enquire_lexicon with non-matching query: %v", err)
	}
	textNoMatches := resNoMatches.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(textNoMatches, "No matches found") {
		t.Errorf("Expected response text to contain 'No matches found', got: %s", textNoMatches)
	}

	// 5. Test 'get_word_details' with a dummy ID (or we can extract a real ID from textResult)
	var testWord *index.FlatWord
	for _, w := range lexiconIndex.Words {
		if w.Word != "" && len(w.Refs) > 0 {
			testWord = w
			break
		}
	}
	if testWord == nil {
		t.Skip("No words with references found in index for testing detail/derivations")
		return
	}

	resDetails, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "get_word_details",
		Arguments: map[string]any{"id": testWord.ID},
	})
	if err != nil {
		t.Fatalf("Failed to call get_word_details: %v", err)
	}
	textDetails := resDetails.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(textDetails, testWord.Word) {
		t.Errorf("Expected word details to contain word %q, got: %s", testWord.Word, textDetails)
	}

	// 6. Test 'get_derivations'
	resDerivs, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "get_derivations",
		Arguments: map[string]any{"id": testWord.ID, "direction": "ancestors"},
	})
	if err != nil {
		t.Fatalf("Failed to call get_derivations: %v", err)
	}
	textDerivs := resDerivs.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(textDerivs, "ancestors") && !strings.Contains(textDerivs, "No ancestors found") {
		t.Errorf("Unexpected get_derivations output: %s", textDerivs)
	}

	// 7. Test 'get_etymology_graph' on real embedded Eldamo entries (saila + indo)
	resGraph, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "get_etymology_graph",
		Arguments: map[string]any{
			"ids":       []string{"662130851", "1583596137"},
			"direction": "ancestors",
			"max_depth": 3,
			"format":    "both",
			"title":     "Sapience · etymological backbone",
		},
	})
	if err != nil {
		t.Fatalf("Failed to call get_etymology_graph: %v", err)
	}
	if len(resGraph.Content) == 0 {
		t.Fatal("Expected get_etymology_graph response content, got empty")
	}
	textGraph := resGraph.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(textGraph, "SAY") || !strings.Contains(textGraph, "indō") {
		t.Errorf("Expected resolved real ancestors (SAY, indō) in get_etymology_graph response, got: %s", textGraph)
	}
	if resGraph.StructuredContent == nil {
		t.Fatal("Expected dual-emit StructuredContent for get_etymology_graph, got nil")
	}
	scBytes, _ := json.Marshal(resGraph.StructuredContent)
	if !strings.Contains(string(scBytes), "digraph etymology_lineage") {
		t.Errorf("Expected DOT output in get_etymology_graph StructuredContent, got: %s", string(scBytes))
	}
}

func TestMcpMultiplexerRouting(t *testing.T) {
	server := createMCPServer()
	mux := transport.NewMultiplexer(func(*http.Request) *mcp.Server { return server }, nil)

	// Bare POST with X-Mcp-Force-Sse must still route to StreamableHTTPHandler (not legacy SSE 400).
	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2026-07-28","capabilities":{},"clientInfo":{"name":"agy","version":"1.0.0"}}}`
	req := httptest.NewRequest(http.MethodPost, "/sse", strings.NewReader(initBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("X-Mcp-Force-Sse", "true")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("POST /sse with X-Mcp-Force-Sse = %d, want 200 (body: %s)", w.Code, w.Body.String())
	}

	// GET sets X-Accel-Buffering: no for reverse-proxy SSE streams.
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately so legacy SSE stream exits without blocking
	getReq := httptest.NewRequest(http.MethodGet, "/sse", nil).WithContext(ctx)
	getReq.Header.Set("X-Mcp-Force-Sse", "true")
	gw := httptest.NewRecorder()
	mux.ServeHTTP(gw, getReq)
	if got := gw.Header().Get("X-Accel-Buffering"); got != "no" {
		t.Errorf("GET /sse X-Accel-Buffering = %q, want %q", got, "no")
	}
}

// TestRootPathMountedForBaseURLProbes verifies the MCP transport is reachable at
// the exact base path (so clients like Gemini Spark that probe POST / and HEAD /
// get an auth challenge instead of a 404), while the "/{$}" pattern keeps
// unknown paths returning 404.
func TestRootPathMountedForBaseURLProbes(t *testing.T) {
	t.Setenv("AUTH_BYPASS", "")

	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK) // only reached when authenticated
	})
	secured := oauthMiddleware(inner)

	mux := http.NewServeMux()
	mux.Handle("/{$}", secured)
	mux.Handle("/sse", secured)

	// Base-URL probes reach the auth-gated transport -> 401, not a bare 404.
	for _, m := range []string{"POST", "HEAD", "GET"} {
		req := httptest.NewRequest(m, "/", nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code == http.StatusNotFound {
			t.Errorf("%s / returned 404; expected transport mounted at root to issue an auth challenge", m)
		}
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s / expected 401 (unauthenticated transport), got %d", m, w.Code)
		}
	}

	// Unknown paths still 404 — the root pattern is exact-match only.
	req := httptest.NewRequest("GET", "/favicon.ico", nil)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("expected 404 for unknown path /favicon.ico, got %d", w.Code)
	}
}

func TestOAuthDiscovery(t *testing.T) {
	// Test standard GET request to discovery endpoint
	req := httptest.NewRequest("GET", "/.well-known/oauth-authorization-server", nil)
	req.Host = "www.mithlond.com"
	w := httptest.NewRecorder()

	handleOAuthDiscovery(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Expected status code 200, got %d", w.Code)
	}

	contentType := w.Header().Get("Content-Type")
	if contentType != "application/json" {
		t.Errorf("Expected Content-Type %q, got %q", "application/json", contentType)
	}
	if acao := w.Header().Get("Access-Control-Allow-Origin"); acao != "*" {
		t.Errorf("handleOAuthDiscovery(GET) Access-Control-Allow-Origin = %q, want %q", acao, "*")
	}

	// Verify JSON structure and dynamic Host inclusion
	var resp map[string]any
	var err error

	// Check decoding
	importDecoder := json.NewDecoder(w.Body)
	if err = importDecoder.Decode(&resp); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	expectedIssuer := "https://www.mithlond.com"
	if resp["issuer"] != expectedIssuer {
		t.Errorf("Expected issuer %q, got %q", expectedIssuer, resp["issuer"])
	}

	expectedAuthEndpoint := "https://www.mithlond.com/mcp-auth"
	if resp["authorization_endpoint"] != expectedAuthEndpoint {
		t.Errorf("Expected authorization_endpoint %q, got %q", expectedAuthEndpoint, resp["authorization_endpoint"])
	}

	expectedTokenEndpoint := "https://www.mithlond.com/api/oauth/token"
	if resp["token_endpoint"] != expectedTokenEndpoint {
		t.Errorf("Expected token_endpoint %q, got %q", expectedTokenEndpoint, resp["token_endpoint"])
	}

	// RFC 7591 DCR must be advertised alongside CIMD so DCR-only clients (Spark)
	// can self-register while CIMD clients keep working.
	expectedRegEndpoint := "https://www.mithlond.com/api/oauth/register"
	if resp["registration_endpoint"] != expectedRegEndpoint {
		t.Errorf("Expected registration_endpoint %q, got %q", expectedRegEndpoint, resp["registration_endpoint"])
	}
	if resp["client_id_metadata_document_supported"] != true {
		t.Errorf("Expected CIMD support to remain advertised alongside DCR")
	}

	// Test OPTIONS CORS preflight
	reqOpt := httptest.NewRequest(http.MethodOptions, "/.well-known/oauth-authorization-server", nil)
	wOpt := httptest.NewRecorder()
	handleOAuthDiscovery(wOpt, reqOpt)
	if wOpt.Code != http.StatusNoContent {
		t.Errorf("handleOAuthDiscovery(OPTIONS) = %d, want 204", wOpt.Code)
	}
	if acao := wOpt.Header().Get("Access-Control-Allow-Origin"); acao != "*" {
		t.Errorf("handleOAuthDiscovery(OPTIONS) Access-Control-Allow-Origin = %q, want %q", acao, "*")
	}

	// Test non-GET/OPTIONS request
	reqPost := httptest.NewRequest("POST", "/.well-known/oauth-authorization-server", nil)
	wPost := httptest.NewRecorder()
	handleOAuthDiscovery(wPost, reqPost)
	if wPost.Code != http.StatusMethodNotAllowed {
		t.Errorf("Expected POST to return 405 Method Not Allowed, got %d", wPost.Code)
	}
}

func TestMCPTelemetryMiddleware_ClaimsAndCloudLogging(t *testing.T) {
	rawBytes, err := data.GetJSONL()
	if err != nil {
		t.Fatalf("data.GetJSONL() failed: %v", err)
	}
	lexiconIndex, err = index.NewIndex(rawBytes)
	if err != nil {
		t.Fatalf("index.NewIndex() failed: %v", err)
	}

	var logBuf bytes.Buffer
	testLogger := telemetry.NewCloudLoggingLogger(&logBuf, slog.LevelInfo)
	origLogger := slog.Default()
	slog.SetDefault(testLogger)
	t.Cleanup(func() { slog.SetDefault(origLogger) })

	server := createMCPServer()
	mux := transport.NewMultiplexer(
		func(*http.Request) *mcp.Server { return server },
		&transport.MultiplexerOptions{
			Logger:           testLogger,
			TrustedProxyHops: 1,
			TraceProjectID:   "test-proj",
		},
	)

	testUser := &User{UID: "user-42", Scopes: []string{"lexicon:read"}}
	validToken, err := generateJWT(testUser, "https://client.example/meta.json", "https://candir.mithlond.com", time.Hour, "access")
	if err != nil {
		t.Fatalf("generateJWT failed: %v", err)
	}

	payload := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}},"name":"enquire_lexicon","arguments":{"query":"star"}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+validToken)
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "enquire_lexicon")
	req.Header.Set("X-Cloud-Trace-Context", "0123456789abcdef0123456789abcdef/1;o=1")
	req.Header.Set("X-Forwarded-For", "198.51.100.9")

	w := httptest.NewRecorder()
	oauthMiddleware(mux).ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /mcp = %d, want 200 (body: %s)", w.Code, w.Body.String())
	}

	// Find the canonical mcp_request_completed JSON log line.
	var found map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logBuf.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["event"] == "mcp_request_completed" {
			found = entry
			break
		}
	}
	if found == nil {
		t.Fatalf("expected mcp_request_completed event in Cloud Logging JSON output, got:\n%s", logBuf.String())
	}
	if found["severity"] != "INFO" {
		t.Errorf("severity = %v, want INFO", found["severity"])
	}
	if found["method"] != "tools/call" || found["tool"] != "enquire_lexicon" {
		t.Errorf("method/tool = %v/%v, want tools/call/enquire_lexicon", found["method"], found["tool"])
	}
	if found["sub"] != "user-42" || found["client_id"] != "https://client.example/meta.json" {
		t.Errorf("sub/client_id = %v/%v, want user-42 / https://client.example/meta.json", found["sub"], found["client_id"])
	}
	if found["transport"] != telemetry.TransportStreamableHTTP {
		t.Errorf("transport = %v, want %s", found["transport"], telemetry.TransportStreamableHTTP)
	}
	if found["protocol_version"] != "2026-07-28" {
		t.Errorf("protocol_version = %v, want 2026-07-28", found["protocol_version"])
	}
	if found["logging.googleapis.com/trace"] != "projects/test-proj/traces/0123456789abcdef0123456789abcdef" {
		t.Errorf("trace = %v, want projects/test-proj/traces/0123456789abcdef0123456789abcdef", found["logging.googleapis.com/trace"])
	}
}

func TestOAuthMiddleware_RedactsAuthorizationHeaderOnInvalidToken(t *testing.T) {
	var logBuf bytes.Buffer
	origLogger := slog.Default()
	slog.SetDefault(telemetry.NewCloudLoggingLogger(&logBuf, slog.LevelInfo))
	t.Cleanup(func() { slog.SetDefault(origLogger) })

	const secretToken = "super-secret-invalid-bearer-token-xyz"
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+secretToken)
	w := httptest.NewRecorder()

	oauthMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w.Code)
	}
	out := logBuf.String()
	if strings.Contains(out, secretToken) {
		t.Errorf("invalid-token log leaked Authorization bearer token:\n%s", out)
	}
	if !strings.Contains(out, `"event":"oauth_rejected"`) {
		t.Errorf("expected structured oauth_rejected event in logs, got:\n%s", out)
	}
}

func TestProtectedResourceMetadata(t *testing.T) {
	decode := func(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		if w.Code != http.StatusOK {
			t.Fatalf("Expected status code 200, got %d", w.Code)
		}
		if ct := w.Header().Get("Content-Type"); ct != "application/json" {
			t.Errorf("Expected Content-Type %q, got %q", "application/json", ct)
		}
		var resp map[string]any
		if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
			t.Fatalf("Failed to decode response: %v", err)
		}
		return resp
	}

	// 1. Bare path: resource identifier is the base URL, and the authorization
	//    server points back to this host's RFC 8414 document.
	req := httptest.NewRequest("GET", "/.well-known/oauth-protected-resource", nil)
	req.Host = "candir.mithlond.com"
	w := httptest.NewRecorder()
	handleProtectedResourceMetadata(w, req)
	resp := decode(t, w)

	if resp["resource"] != "https://candir.mithlond.com" {
		t.Errorf("handleProtectedResourceMetadata(/) resource = %q, want %q", resp["resource"], "https://candir.mithlond.com")
	}
	authServers, ok := resp["authorization_servers"].([]any)
	if !ok || len(authServers) != 1 || authServers[0] != "https://candir.mithlond.com" {
		t.Errorf("handleProtectedResourceMetadata(/) authorization_servers = %v, want [https://candir.mithlond.com]", resp["authorization_servers"])
	}

	// 2. Resource-path-suffixed variant (RFC 9728): resource reflects the /sse path.
	reqSSE := httptest.NewRequest("GET", "/.well-known/oauth-protected-resource/sse", nil)
	reqSSE.Host = "candir.mithlond.com"
	wSSE := httptest.NewRecorder()
	handleProtectedResourceMetadata(wSSE, reqSSE)
	respSSE := decode(t, wSSE)
	if respSSE["resource"] != "https://candir.mithlond.com/sse" {
		t.Errorf("handleProtectedResourceMetadata(/sse) resource = %q, want %q", respSSE["resource"], "https://candir.mithlond.com/sse")
	}

	// 3. Non-GET (other than OPTIONS) is rejected.
	reqPost := httptest.NewRequest("POST", "/.well-known/oauth-protected-resource", nil)
	wPost := httptest.NewRecorder()
	handleProtectedResourceMetadata(wPost, reqPost)
	if wPost.Code != http.StatusMethodNotAllowed {
		t.Errorf("Expected POST to return 405 Method Not Allowed, got %d", wPost.Code)
	}

	// 4. Preflight OPTIONS returns CORS headers and 204.
	reqOpt := httptest.NewRequest("OPTIONS", "/.well-known/oauth-protected-resource", nil)
	wOpt := httptest.NewRecorder()
	handleProtectedResourceMetadata(wOpt, reqOpt)
	if wOpt.Code != http.StatusNoContent {
		t.Errorf("Expected OPTIONS to return 204, got %d", wOpt.Code)
	}
	if wOpt.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("Expected permissive CORS on OPTIONS preflight")
	}
}

// TestUnauthorizedChallengePointsToPRM verifies the 401 WWW-Authenticate header
// carries the RFC 9728 resource_metadata pointer so clients can discover the
// Protected Resource Metadata document.
func TestUnauthorizedChallengePointsToPRM(t *testing.T) {
	t.Setenv("AUTH_BYPASS", "")

	dummy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest("GET", "/sse", nil)
	req.Host = "candir.mithlond.com"
	w := httptest.NewRecorder()

	oauthMiddleware(dummy).ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("Expected 401, got %d", w.Code)
	}
	challenge := w.Header().Get("WWW-Authenticate")
	want := `resource_metadata="https://candir.mithlond.com/.well-known/oauth-protected-resource"`
	if !strings.Contains(challenge, want) {
		t.Errorf("Expected WWW-Authenticate to contain %q, got %q", want, challenge)
	}
}

func TestSSRFBlocking(t *testing.T) {
	client := SafeHTTPClient()

	// 1. Try to fetch a loopback address (IsLoopback is blocked)
	_, err := client.Get("http://127.0.0.1:1234/internal")
	if err == nil {
		t.Fatal("Expected local loopback request to be blocked by SSRF dialer")
	}
	if !strings.Contains(err.Error(), "connection to private/loopback IP blocked") {
		t.Errorf("Expected connection blocked error, got: %v", err)
	}

	// 2. Try to fetch a private IP address (IsPrivate is blocked)
	_, err = client.Get("http://192.168.1.1:80/status")
	if err == nil {
		t.Fatal("Expected private IP request to be blocked by SSRF dialer")
	}
}

func TestCIMDParsing(t *testing.T) {
	// Start an HTTPS mock server that serves valid CIMD metadata and test
	// redirect/validation edge cases enforced by mcpkit/authutil.FetchCIMD.
	var lastRawQuery string
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastRawQuery = r.URL.RawQuery
		switch r.URL.Path {
		case "/metadata.json":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ClientIDMetadata{
				ClientID:     "https://" + r.Host + "/metadata.json",
				ClientName:   "Test AI Client",
				RedirectURIs: []string{"http://localhost:8080/callback"},
			})
		case "/redirect.json":
			http.Redirect(w, r, "/metadata.json", http.StatusFound)
		case "/bad-redirect-uri.json":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(ClientIDMetadata{
				ClientID:     "https://" + r.Host + "/bad-redirect-uri.json",
				ClientName:   "Bad Redirect Client",
				RedirectURIs: []string{"javascript:alert(1)"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	// Inject the TLS test client cleanly (authutil.FetchCIMD copies it and
	// disables redirects without mutating ts.Client()).
	origClient := cimdHTTPClient
	cimdHTTPClient = ts.Client()
	t.Cleanup(func() { cimdHTTPClient = origClient })

	t.Run("valid HTTPS CIMD document without query mutation", func(t *testing.T) {
		meta, err := FetchAndValidateCIMD(context.Background(), ts.URL+"/metadata.json")
		if err != nil {
			t.Fatalf("Failed to fetch and validate CIMD: %v", err)
		}
		if meta.ClientName != "Test AI Client" {
			t.Errorf("Expected ClientName %q, got %q", "Test AI Client", meta.ClientName)
		}
		if lastRawQuery != "" {
			t.Errorf("Expected unmodified CIMD URL query, got %q", lastRawQuery)
		}
	})

	t.Run("rejects HTTP redirects on CIMD endpoint", func(t *testing.T) {
		if _, err := FetchAndValidateCIMD(context.Background(), ts.URL+"/redirect.json"); err == nil {
			t.Fatal("Expected redirect on CIMD endpoint to be rejected")
		}
	})

	t.Run("rejects invalid redirect_uri inside CIMD document", func(t *testing.T) {
		if _, err := FetchAndValidateCIMD(context.Background(), ts.URL+"/bad-redirect-uri.json"); err == nil {
			t.Fatal("Expected invalid javascript: redirect_uri in CIMD document to be rejected")
		}
	})

	t.Run("rejects non-HTTPS, fragment, root-only, and dot-segment CIMD URLs", func(t *testing.T) {
		invalidURLs := []string{
			"http://localhost:9999/metadata.json",
			"https://client.example.com/",
			"https://client.example.com/metadata.json#frag",
			"https://client.example.com/a/../metadata.json",
		}
		for _, raw := range invalidURLs {
			if _, err := FetchAndValidateCIMD(context.Background(), raw); err == nil {
				t.Errorf("Expected invalid CIMD URL %q to be rejected", raw)
			}
		}
	})
}

func TestJWTGenerationAndValidation(t *testing.T) {
	testUser := &User{
		UID:    "test-user-uid",
		Scopes: []string{"lexicon:read"},
		Roles:  []string{"user"},
	}
	userUID := testUser.UID
	clientID := "https://client.com/metadata.json"
	issuer := "https://www.mithlond.com"

	// 1. Generate access token
	tokenStr, err := generateJWT(testUser, clientID, issuer, 1*time.Hour, "access")
	if err != nil {
		t.Fatalf("Failed to generate JWT: %v", err)
	}

	// 2. Parse and validate
	token, err := jwt.Parse(tokenStr, func(token *jwt.Token) (any, error) {
		return jwtSigningKey, nil
	})
	if err != nil {
		t.Fatalf("Failed to parse JWT: %v", err)
	}

	if !token.Valid {
		t.Fatal("Expected JWT to be valid")
	}

	claims, ok := token.Claims.(jwt.MapClaims)
	if !ok {
		t.Fatal("Failed to extract claims")
	}

	if claims["sub"] != userUID {
		t.Errorf("Expected sub %q, got %q", userUID, claims["sub"])
	}
	if claims["client_id"] != clientID {
		t.Errorf("Expected client_id %q, got %q", clientID, claims["client_id"])
	}
	if claims["type"] != "access" {
		t.Errorf("Expected type %q, got %q", "access", claims["type"])
	}
}

func TestOAuthMiddlewareSecurity(t *testing.T) {
	// Start a mock server wrapped in oauthMiddleware
	dummyHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("Access Granted"))
	})

	secured := oauthMiddleware(dummyHandler)
	ts := httptest.NewServer(secured)
	defer ts.Close()

	// 1. Test request without any token (should be blocked with 401 Unauthorized)
	reqNoToken, _ := http.NewRequest("GET", ts.URL, nil)
	respNoToken, err := http.DefaultClient.Do(reqNoToken)
	if err != nil {
		t.Fatalf("Request failed: %v", err)
	}
	if respNoToken.StatusCode != http.StatusUnauthorized {
		t.Errorf("Expected status 401 Unauthorized, got %d", respNoToken.StatusCode)
	}

	// 2. Test request with an invalid token (should be blocked with 401 Unauthorized)
	reqInvalidToken, _ := http.NewRequest("GET", ts.URL, nil)
	reqInvalidToken.Header.Set("Authorization", "Bearer invalid-gobbldygook-token")
	respInvalidToken, err := http.DefaultClient.Do(reqInvalidToken)
	if err != nil {
		t.Fatalf("Request failed: %v", err)
	}
	if respInvalidToken.StatusCode != http.StatusUnauthorized {
		t.Errorf("Expected status 401, got %d", respInvalidToken.StatusCode)
	}

	// 3. Test request with a VALID access token generated by our helper!
	testUser := &User{
		UID:    "user-123",
		Scopes: []string{"lexicon:read"},
		Roles:  []string{"user"},
	}
	validToken, err := generateJWT(testUser, "https://client.com/metadata.json", "https://www.mithlond.com", 1*time.Hour, "access")
	if err != nil {
		t.Fatalf("Failed to generate JWT: %v", err)
	}

	reqValidToken, _ := http.NewRequest("GET", ts.URL, nil)
	reqValidToken.Header.Set("Authorization", "Bearer "+validToken)
	respValidToken, err := http.DefaultClient.Do(reqValidToken)
	if err != nil {
		t.Fatalf("Request failed: %v", err)
	}
	if respValidToken.StatusCode != http.StatusOK {
		t.Errorf("Expected status 200 OK, got %d", respValidToken.StatusCode)
	}
}

func TestStreamableHTTPStateless_StaleSessionID(t *testing.T) {
	rawBytes, err := data.GetJSONL()
	if err != nil {
		t.Fatalf("Failed to decompress embedded dataset: %v", err)
	}
	lexiconIndex, err = index.NewIndex(rawBytes)
	if err != nil {
		t.Fatalf("Failed to initialize search index: %v", err)
	}

	server := createMCPServer()
	handler := transport.NewMultiplexer(func(*http.Request) *mcp.Server { return server }, nil)

	testMux := http.NewServeMux()
	testMux.Handle("/sse", handler)
	ts := httptest.NewServer(testMux)
	defer ts.Close()

	// 1. Send initialize request with a non-existent / stale session ID (simulating client reconnect after restart)
	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"antigravity","version":"1.0.0"}}}`
	req, err := http.NewRequest("POST", ts.URL+"/sse", strings.NewReader(initBody))
	if err != nil {
		t.Fatalf("Failed to create request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Session-Id", "6TVNKDE37CG5ND26SKQZ4MVOTU")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	// In stateful mode without our fix, this would return 404 "session not found".
	// In stateless mode, it must succeed (200 OK).
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200 OK for stale session ID in stateless mode, got %d", resp.StatusCode)
	}

	// 2. Send tools/call directly with a stale session ID in stateless mode
	callBody := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"enquire_lexicon","arguments":{"query":"star"}}}`
	callReq, err := http.NewRequest("POST", ts.URL+"/sse", strings.NewReader(callBody))
	if err != nil {
		t.Fatalf("Failed to create call request: %v", err)
	}
	callReq.Header.Set("Content-Type", "application/json")
	callReq.Header.Set("Accept", "application/json, text/event-stream")
	callReq.Header.Set("Mcp-Session-Id", "DEADBEEF-STALE-SESSION-ID")

	callResp, err := http.DefaultClient.Do(callReq)
	if err != nil {
		t.Fatalf("Call request failed: %v", err)
	}
	defer func() { _ = callResp.Body.Close() }()

	if callResp.StatusCode != http.StatusOK {
		t.Fatalf("Expected status 200 OK for tool call with stale session ID in stateless mode, got %d", callResp.StatusCode)
	}
}

func TestStreamableHTTPClient_ModernCapabilities(t *testing.T) {
	rawBytes, err := data.GetJSONL()
	if err != nil {
		t.Fatalf("data.GetJSONL() failed: %v", err)
	}
	lexiconIndex, err = index.NewIndex(rawBytes)
	if err != nil {
		t.Fatalf("index.NewIndex() failed: %v", err)
	}

	server := createMCPServer()
	handler := transport.NewMultiplexer(func(*http.Request) *mcp.Server { return server }, nil)

	testMux := http.NewServeMux()
	testMux.Handle("/mcp", handler)
	ts := httptest.NewServer(testMux)
	defer ts.Close()

	ctx := t.Context()
	clientTransport := &mcp.StreamableClientTransport{
		Endpoint:             ts.URL + "/mcp",
		DisableStandaloneSSE: true,
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "eldamo-streamable-test", Version: "1.0.0"}, nil)
	cs, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client.Connect(%q) failed: %v", clientTransport.Endpoint, err)
	}
	defer func() { _ = cs.Close() }()

	// 1. Tools have complete annotations and icons
	toolsRes, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("cs.ListTools(nil) failed: %v", err)
	}
	if len(toolsRes.Tools) < 4 {
		t.Fatalf("cs.ListTools(nil) count = %d, want >= 4", len(toolsRes.Tools))
	}
	for _, tool := range toolsRes.Tools {
		if tool.Annotations == nil || tool.Annotations.DestructiveHint == nil || tool.Annotations.OpenWorldHint == nil {
			t.Errorf("tool %q missing complete ToolAnnotations: %+v", tool.Name, tool.Annotations)
		}
		if len(tool.Icons) == 0 {
			t.Errorf("tool %q missing Icons", tool.Name)
		}
	}

	// 2. Resource template eldamo://word/{id} reads a real embedded entry
	tpls, err := cs.ListResourceTemplates(ctx, nil)
	if err != nil {
		t.Fatalf("cs.ListResourceTemplates(nil) failed: %v", err)
	}
	if len(tpls.ResourceTemplates) != 1 || tpls.ResourceTemplates[0].URITemplate != eldamoWordURITemplate {
		t.Fatalf("cs.ListResourceTemplates(nil) = %+v, want %q", tpls.ResourceTemplates, eldamoWordURITemplate)
	}

	matches := lexiconIndex.SearchPrefix("elen", "q", "", "")
	if len(matches) == 0 {
		t.Fatal("SearchPrefix(elen, q) returned no words for resource template test")
	}
	wordURI := eldamoWordResourcePrefix + matches[0].ID
	wordRes, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: wordURI})
	if err != nil {
		t.Fatalf("cs.ReadResource(%q) failed: %v", wordURI, err)
	}
	if len(wordRes.Contents) == 0 || !strings.Contains(wordRes.Contents[0].Text, matches[0].ID) {
		t.Errorf("cs.ReadResource(%q) = %+v, want entry containing %q", wordURI, wordRes.Contents, matches[0].ID)
	}

	// 3. Argument completions for prompt language and resource word prefix
	langComp, err := cs.Complete(ctx, &mcp.CompleteParams{
		Ref:      &mcp.CompleteReference{Type: "ref/prompt", Name: "tolkien-translation"},
		Argument: mcp.CompleteParamsArgument{Name: "language", Value: "qu"},
	})
	if err != nil {
		t.Fatalf("cs.Complete(tolkien-translation, qu) failed: %v", err)
	}
	if len(langComp.Completion.Values) != 1 || langComp.Completion.Values[0] != "quenya" {
		t.Errorf("cs.Complete(tolkien-translation, qu) = %v, want [quenya]", langComp.Completion.Values)
	}

	diagLangComp, err := cs.Complete(ctx, &mcp.CompleteParams{
		Ref:      &mcp.CompleteReference{Type: "ref/prompt", Name: "etymology-diagram"},
		Argument: mcp.CompleteParamsArgument{Name: "language", Value: "bo"},
	})
	if err != nil {
		t.Fatalf("cs.Complete(etymology-diagram, bo) failed: %v", err)
	}
	if len(diagLangComp.Completion.Values) != 1 || diagLangComp.Completion.Values[0] != "both" {
		t.Errorf("cs.Complete(etymology-diagram, bo) = %v, want [both]", diagLangComp.Completion.Values)
	}

	wordComp, err := cs.Complete(ctx, &mcp.CompleteParams{
		Ref:      &mcp.CompleteReference{Type: "ref/resource", URI: eldamoWordURITemplate},
		Argument: mcp.CompleteParamsArgument{Name: "id", Value: "elen"},
	})
	if err != nil {
		t.Fatalf("cs.Complete(eldamo://word/{id}, elen) failed: %v", err)
	}
	if len(wordComp.Completion.Values) == 0 {
		t.Errorf("cs.Complete(eldamo://word/{id}, elen) returned 0 matches, want > 0")
	}

	// 4. SEP-2549 caching policy on immutable embedded lexicon
	var listCache, resCache mcp.Cacheable
	setEldamoCacheablePolicy(ctx, &mcp.ListToolsRequest{Params: &mcp.ListToolsParams{}}, &listCache)
	setEldamoCacheablePolicy(ctx, &mcp.ReadResourceRequest{Params: &mcp.ReadResourceParams{URI: wordURI}}, &resCache)
	if listCache.TTLMs != eldamoListCacheTTLMs || listCache.CacheScope != "public" {
		t.Errorf("setEldamoCacheablePolicy(ListTools) = %+v, want ttl=%d scope=public", listCache, eldamoListCacheTTLMs)
	}
	if resCache.TTLMs != eldamoResourceCacheTTLMs || resCache.CacheScope != "public" {
		t.Errorf("setEldamoCacheablePolicy(ReadResource) = %+v, want ttl=%d scope=public", resCache, eldamoResourceCacheTTLMs)
	}

	// Regression: typed-nil params (e.g. JSON-RPC request omitting "params") must not panic.
	var nilParamsCache mcp.Cacheable
	setEldamoCacheablePolicy(t.Context(), &mcp.ServerRequest[*mcp.ReadResourceParams]{Params: nil}, &nilParamsCache)
	if nilParamsCache.TTLMs != eldamoListCacheTTLMs {
		t.Errorf("setEldamoCacheablePolicy(nil ReadResourceParams) TTLMs = %d, want %d", nilParamsCache.TTLMs, eldamoListCacheTTLMs)
	}
}

func TestSEP2640SkillsExtension(t *testing.T) {
	var logBuf bytes.Buffer
	origLogger := slog.Default()
	slog.SetDefault(telemetry.NewCloudLoggingLogger(&logBuf, slog.LevelInfo))
	t.Cleanup(func() { slog.SetDefault(origLogger) })

	server := createMCPServer()
	mux := http.NewServeMux()
	mux.Handle("/mcp", transport.NewMultiplexer(func(*http.Request) *mcp.Server { return server }, nil))
	ts := httptest.NewServer(mux)
	defer ts.Close()

	postRPC := func(id int, method string, params map[string]any, mcpName string) (int, map[string]any) {
		t.Helper()
		payload := map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  method,
		}
		if params != nil {
			payload["params"] = params
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("json.Marshal(%s) failed: %v", method, err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/mcp", bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("http.NewRequest(%s) failed: %v", method, err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("MCP-Protocol-Version", "2026-07-28")
		req.Header.Set("Mcp-Method", method)
		if mcpName != "" {
			req.Header.Set("Mcp-Name", mcpName)
		}

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("POST %s failed: %v", method, err)
		}
		defer func() { _ = resp.Body.Close() }()

		var body bytes.Buffer
		_, _ = body.ReadFrom(resp.Body)
		text := body.String()
		jsonLine := text
		for line := range strings.SplitSeq(text, "\n") {
			if after, ok := strings.CutPrefix(line, "data: "); ok {
				jsonLine = after
				break
			}
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(jsonLine), &out); err != nil {
			t.Fatalf("unmarshal %s response (%q) failed: %v", method, text, err)
		}
		return len(jsonLine), out
	}

	requireResult := func(method string, resp map[string]any) map[string]any {
		t.Helper()
		res, ok := resp["result"].(map[string]any)
		if !ok {
			t.Fatalf("RPC %s returned non-result payload: %v", method, resp)
		}
		return res
	}

	v26Meta := map[string]any{
		"io.modelcontextprotocol/protocolVersion":    "2026-07-28",
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "sep2640-test", "version": "1.0.0"},
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
	}

	// 1. server/discover advertises io.modelcontextprotocol/skills (directoryRead: true)
	// and preserves omission of deprecated SEP-2577 logging.
	_, discRaw := postRPC(1, "server/discover", map[string]any{"_meta": v26Meta}, "")
	disc := requireResult("server/discover", discRaw)
	caps := disc["capabilities"].(map[string]any)
	if _, hasLogging := caps["logging"]; hasLogging {
		t.Errorf("server/discover unexpectedly advertised deprecated logging capability: %v", caps["logging"])
	}
	exts := caps["extensions"].(map[string]any)
	skillsExt := exts[mcpskills.ExtensionID].(map[string]any)
	if skillsExt["directoryRead"] != true {
		t.Errorf("server/discover extensions[%q] = %v, want directoryRead=true", mcpskills.ExtensionID, skillsExt)
	}

	// 2. skills/list returns all 5 skills with resultType="complete" and 1h public cacheability.
	_, listRaw := postRPC(2, "skills/list", map[string]any{"_meta": v26Meta}, "")
	listRes := requireResult("skills/list", listRaw)
	if listRes["resultType"] != "complete" {
		t.Errorf("skills/list resultType = %v, want complete", listRes["resultType"])
	}
	if listRes["ttlMs"] != float64(eldamoResourceCacheTTLMs) || listRes["cacheScope"] != "public" {
		t.Errorf("skills/list cacheability = (ttlMs=%v, scope=%v), want (%d, public)",
			listRes["ttlMs"], listRes["cacheScope"], eldamoResourceCacheTTLMs)
	}
	skillList := listRes["skills"].([]any)
	if len(skillList) != 7 {
		t.Fatalf("skills/list count = %d, want 7", len(skillList))
	}

	// 2b. Regression (mcpkit v0.2.4): skills/list omitting "params" must not panic
	// inside telemetry.extractClientInfo or setEldamoCacheablePolicy.
	// With MCP-Protocol-Version: 2026-07-28 it returns a clean -32602 validation error.
	_, v26BareRaw := postRPC(20, "skills/list", nil, "")
	if errObj, ok := v26BareRaw["error"].(map[string]any); !ok || errObj["code"] != float64(-32602) {
		t.Fatalf("skills/list(no-params, v26) = %v, want JSON-RPC -32602 error without panic", v26BareRaw)
	}
	// Without the v26 header, omitting "params" succeeds and lists all 4 skills.
	bareReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":21,"method":"skills/list"}`))
	if err != nil {
		t.Fatalf("http.NewRequest(bare skills/list) failed: %v", err)
	}
	bareReq.Header.Set("Content-Type", "application/json")
	bareReq.Header.Set("Accept", "application/json, text/event-stream")
	bareResp, err := http.DefaultClient.Do(bareReq)
	if err != nil {
		t.Fatalf("POST bare skills/list failed: %v", err)
	}
	defer func() { _ = bareResp.Body.Close() }()
	if bareResp.StatusCode != http.StatusOK {
		t.Fatalf("POST bare skills/list status = %d, want 200", bareResp.StatusCode)
	}
	var bareBuf bytes.Buffer
	_, _ = bareBuf.ReadFrom(bareResp.Body)
	bareLine := bareBuf.String()
	for line := range strings.SplitSeq(bareBuf.String(), "\n") {
		if after, ok := strings.CutPrefix(line, "data: "); ok {
			bareLine = after
			break
		}
	}
	var bareOut map[string]any
	if err := json.Unmarshal([]byte(bareLine), &bareOut); err != nil {
		t.Fatalf("unmarshal bare skills/list (%q) failed: %v", bareBuf.String(), err)
	}
	bareRes := requireResult("skills/list(bare)", bareOut)
	if got := len(bareRes["skills"].([]any)); got != 7 {
		t.Fatalf("skills/list(bare) count = %d, want 7", got)
	}

	// 3. skills/get returns skill://etymology-diagram/SKILL.md and -32602 for unknown URI.
	_, getRaw := postRPC(3, "skills/get", map[string]any{
		"_meta": v26Meta,
		"uri":   "skill://etymology-diagram/SKILL.md",
	}, "")
	getRes := requireResult("skills/get", getRaw)
	if getRes["resultType"] != "complete" {
		t.Errorf("skills/get resultType = %v, want complete", getRes["resultType"])
	}
	diagSkill := getRes["skill"].(map[string]any)
	diagResources := diagSkill["resources"].([]any)
	if len(diagResources) != 3 {
		t.Fatalf("skills/get(etymology-diagram) resources len = %d, want 3", len(diagResources))
	}
	advertised := make(map[string]struct {
		digest string
		size   int64
	}, len(diagResources))
	for _, r := range diagResources {
		rm := r.(map[string]any)
		advertised[rm["uri"].(string)] = struct {
			digest string
			size   int64
		}{
			digest: rm["digest"].(string),
			size:   int64(rm["size"].(float64)),
		}
	}

	_, errRaw := postRPC(4, "skills/get", map[string]any{
		"_meta": v26Meta,
		"uri":   "skill://does-not-exist/SKILL.md",
	}, "")
	rpcErr, ok := errRaw["error"].(map[string]any)
	if !ok || rpcErr["code"] != float64(-32602) {
		t.Errorf("skills/get(unknown) error = %v, want JSON-RPC code -32602", errRaw["error"])
	}

	// 4. resources/directory/read lists skill://etymology-diagram and skill://etymology-diagram/scripts.
	_, dirRaw := postRPC(5, "resources/directory/read", map[string]any{
		"_meta": v26Meta,
		"uri":   "skill://etymology-diagram",
	}, "")
	dirRes := requireResult("resources/directory/read", dirRaw)
	if len(dirRes["resources"].([]any)) != 2 {
		t.Errorf("resources/directory/read(skill://etymology-diagram) count = %d, want 2", len(dirRes["resources"].([]any)))
	}

	_, scriptsDirRaw := postRPC(6, "resources/directory/read", map[string]any{
		"_meta": v26Meta,
		"uri":   "skill://etymology-diagram/scripts",
	}, "")
	scriptsDirRes := requireResult("resources/directory/read", scriptsDirRaw)
	if len(scriptsDirRes["resources"].([]any)) != 2 {
		t.Errorf("resources/directory/read(skill://etymology-diagram/scripts) count = %d, want 2", len(scriptsDirRes["resources"].([]any)))
	}

	// 5. resources/read returns exact raw bytes matching advertised SHA-256 digest and size.
	for i, uri := range []string{
		"skill://etymology-diagram/SKILL.md",
		"skill://etymology-diagram/scripts/mithlond.gvpr",
		"skill://etymology-diagram/scripts/render.sh",
	} {
		_, readRaw := postRPC(10+i, "resources/read", map[string]any{
			"_meta": v26Meta,
			"uri":   uri,
		}, uri)
		readRes := requireResult("resources/read", readRaw)
		contents := readRes["contents"].([]any)
		if len(contents) != 1 {
			t.Fatalf("resources/read(%q) contents len = %d, want 1", uri, len(contents))
		}
		text := contents[0].(map[string]any)["text"].(string)
		rawBytes := []byte(text)
		sum := sha256.Sum256(rawBytes)
		gotDigest := "sha256:" + hex.EncodeToString(sum[:])

		want := advertised[uri]
		if int64(len(rawBytes)) != want.size {
			t.Errorf("resources/read(%q) byte size = %d, want %d", uri, len(rawBytes), want.size)
		}
		if gotDigest != want.digest {
			t.Errorf("resources/read(%q) sha256 = %q, want %q", uri, gotDigest, want.digest)
		}
	}

	// 6. setEldamoCacheablePolicy marks skill:// resources public with eldamoResourceCacheTTLMs.
	var skillResCache mcp.Cacheable
	setEldamoCacheablePolicy(t.Context(), &mcp.ReadResourceRequest{
		Params: &mcp.ReadResourceParams{URI: "skill://etymology-diagram/SKILL.md"},
	}, &skillResCache)
	if skillResCache.TTLMs != eldamoResourceCacheTTLMs || skillResCache.CacheScope != "public" {
		t.Errorf("setEldamoCacheablePolicy(skill://) = %+v, want ttl=%d scope=public", skillResCache, eldamoResourceCacheTTLMs)
	}

	// 7. Legacy prompts/get wrapper still serves the exact embedded skill content.
	_, promptRaw := postRPC(20, "prompts/get", map[string]any{
		"_meta":     v26Meta,
		"name":      "etymology-diagram",
		"arguments": map[string]any{"word": "Elendil", "language": "quenya"},
	}, "etymology-diagram")
	promptRes := requireResult("prompts/get", promptRaw)
	msgs := promptRes["messages"].([]any)
	promptText := msgs[0].(map[string]any)["content"].(map[string]any)["text"].(string)
	if !strings.HasPrefix(promptText, skillMarkdown("etymology-diagram")) {
		t.Errorf("prompts/get(etymology-diagram) did not start with Registry.SkillContent")
	}

	// 8. Telemetry middleware logged skills/list with client_name, client_version,
	// and sub-millisecond duration_us, while StatelessServerLogger suppressed
	// go-sdk stateless session connect/disconnect INFO chatter.
	logOut := logBuf.String()
	for _, want := range []string{
		`"event":"mcp_request_completed"`,
		`"method":"skills/list"`,
		`"client_name":"sep2640-test"`,
		`"client_version":"1.0.0"`,
		`"duration_us":`,
	} {
		if !strings.Contains(logOut, want) {
			t.Errorf("expected %s in mcp_request_completed log, got:\n%s", want, logOut)
		}
	}
	if strings.Contains(logOut, `"server session connected"`) || strings.Contains(logOut, `"server session disconnected"`) {
		t.Errorf("expected stateless go-sdk session connect/disconnect INFO logs to be suppressed, got:\n%s", logOut)
	}
}

func TestRenderElvishAudioHandler(t *testing.T) {
	t.Run("defaults to ef_dora and surfaces canonical IPA and syllables", func(t *testing.T) {
		var gotBody map[string]any
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/g2p" || r.Method != http.MethodPost {
				t.Errorf("TTS request = %s %s, want POST /api/g2p", r.Method, r.URL.Path)
			}
			if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
				t.Errorf("decode TTS request body failed: %v", err)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":             "ok",
				"clean_text":         "Namárië",
				"syllables":          "na.MÁ.ri.ë",
				"phonemes":           "naˈmaɾie",
				"canonical_phonemes": "naˈmaːriɛ",
				"audio_url":          "/api/audio/abc123.wav",
			})
		}))
		defer ts.Close()

		t.Setenv("ELVISH_TTS_URL", ts.URL+"/")
		audioCtx := context.WithValue(t.Context(), claimsKey, bypassClaims)

		callRes, structured, err := renderElvishAudioHandler(audioCtx, nil, RenderElvishAudioArgs{
			Text: "Namárië",
		})
		if err != nil {
			t.Fatalf("renderElvishAudioHandler(Namárië) failed: %v", err)
		}
		if gotBody["voice"] != "ef_dora" {
			t.Errorf("TTS payload voice = %v, want ef_dora", gotBody["voice"])
		}
		if gotBody["speed"] != float64(0.8) {
			t.Errorf("TTS payload speed = %v, want 0.8", gotBody["speed"])
		}
		if _, hasLang := gotBody["language"]; hasLang {
			t.Errorf("TTS payload unexpectedly included language=%v when omitted", gotBody["language"])
		}
		if structured == nil {
			t.Fatal("renderElvishAudioHandler returned nil structured result")
		}
		if structured.Voice != "ef_dora" || structured.CanonicalPhonemes != "naˈmaːriɛ" || structured.Syllables != "na.MÁ.ri.ë" {
			t.Errorf("structured result = %+v, want voice=ef_dora canonical=naˈmaːriɛ syllables=na.MÁ.ri.ë", structured)
		}
		if structured.AudioURL != ts.URL+"/api/audio/abc123.wav" {
			t.Errorf("structured AudioURL = %q, want %q", structured.AudioURL, ts.URL+"/api/audio/abc123.wav")
		}
		text := callRes.Content[0].(*mcp.TextContent).Text
		for _, want := range []string{"voice: ef_dora", "Canonical IPA: naˈmaːriɛ", "Syllables: na.MÁ.ri.ë", "Kokoro Phonemes: naˈmaɾie", ts.URL + "/api/audio/abc123.wav"} {
			if !strings.Contains(text, want) {
				t.Errorf("renderElvishAudioHandler text missing %q:\n%s", want, text)
			}
		}
	})

	t.Run("normalizes Eldamo language codes and forwards custom voice", func(t *testing.T) {
		var gotBody map[string]any
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"phonemes":           "ˈbɛlɛɡaɪr",
				"canonical_phonemes": "ˈbɛlɛɡaɪr",
				"syllables":          "BE.le.gaer",
				"audio_url":          "/api/audio/sin.wav",
			})
		}))
		defer ts.Close()
		t.Setenv("ELVISH_TTS_URL", ts.URL)
		audioCtx := context.WithValue(t.Context(), claimsKey, bypassClaims)

		_, structured, err := renderElvishAudioHandler(audioCtx, nil, RenderElvishAudioArgs{
			Text:     "Belegaer",
			Voice:    "if_sara",
			Speed:    0.9,
			Language: "ns",
		})
		if err != nil {
			t.Fatalf("renderElvishAudioHandler(Belegaer, ns) failed: %v", err)
		}
		if gotBody["language"] != "sindarin" {
			t.Errorf("TTS payload language = %v, want sindarin", gotBody["language"])
		}
		if gotBody["voice"] != "if_sara" {
			t.Errorf("TTS payload voice = %v, want if_sara", gotBody["voice"])
		}
		if structured.Language != "sindarin" {
			t.Errorf("structured Language = %q, want sindarin", structured.Language)
		}
	})

	t.Run("surfaces backend 400 detail message", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"detail":"Unsupported voice 'bad_voice'"}`))
		}))
		defer ts.Close()
		t.Setenv("ELVISH_TTS_URL", ts.URL)
		audioCtx := context.WithValue(t.Context(), claimsKey, bypassClaims)

		_, _, err := renderElvishAudioHandler(audioCtx, nil, RenderElvishAudioArgs{
			Text:  "Elen",
			Voice: "bad_voice",
		})
		if err == nil || !strings.Contains(err.Error(), "Unsupported voice 'bad_voice'") {
			t.Errorf("renderElvishAudioHandler(bad_voice) err = %v, want detail message", err)
		}
	})

	t.Run("returns tool error when ELVISH_TTS_URL unset", func(t *testing.T) {
		t.Setenv("ELVISH_TTS_URL", "")
		audioCtx := context.WithValue(t.Context(), claimsKey, bypassClaims)
		res, _, err := renderElvishAudioHandler(audioCtx, nil, RenderElvishAudioArgs{Text: "Elen"})
		if err != nil {
			t.Fatalf("renderElvishAudioHandler(unset URL) returned protocol error %v, want IsError result", err)
		}
		if res == nil || !res.IsError {
			t.Errorf("renderElvishAudioHandler(unset URL) = %+v, want IsError=true", res)
		}
	})

	t.Run("rejects callers lacking audio:generate scope without hitting backend", func(t *testing.T) {
		called := false
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			called = true
			w.WriteHeader(http.StatusOK)
		}))
		defer ts.Close()
		t.Setenv("ELVISH_TTS_URL", ts.URL)

		cases := []struct {
			name string
			ctx  context.Context
		}{
			{"missing claims", t.Context()},
			{"lexicon:read only", context.WithValue(t.Context(), claimsKey, jwt.MapClaims{
				"sub":    "reader-only",
				"scopes": []any{"lexicon:read"},
			})},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res, structured, err := renderElvishAudioHandler(tc.ctx, nil, RenderElvishAudioArgs{Text: "Elen"})
				if err != nil {
					t.Fatalf("renderElvishAudioHandler(%s) protocol err = %v, want IsError result", tc.name, err)
				}
				if res == nil || !res.IsError {
					t.Fatalf("renderElvishAudioHandler(%s) = %+v, want IsError=true", tc.name, res)
				}
				if structured != nil {
					t.Errorf("renderElvishAudioHandler(%s) structured = %+v, want nil", tc.name, structured)
				}
				if called {
					t.Errorf("renderElvishAudioHandler(%s) contacted TTS backend despite missing audio:generate scope", tc.name)
				}
			})
		}
	})
}

func TestMCPToolSchemas_ValidationAndEmptyStructuredOutputs(t *testing.T) {
	if lexiconIndex == nil {
		rawBytes, err := data.GetJSONL()
		if err != nil {
			t.Fatalf("data.GetJSONL() failed: %v", err)
		}
		lexiconIndex, err = index.NewIndex(rawBytes)
		if err != nil {
			t.Fatalf("index.NewIndex() failed: %v", err)
		}
	}

	t.Run("dataset-derived input schemas expose valid enums and allow comma-separated languages", func(t *testing.T) {
		enq := buildEnquireLexiconInputSchema()
		if enq == nil {
			t.Fatal("buildEnquireLexiconInputSchema() returned nil")
		}
		langProp := enq.Properties["language"]
		if langProp == nil {
			t.Fatal("enquire_lexicon missing language property")
		}
		if len(langProp.Enum) != 0 {
			t.Errorf("enquire_lexicon language Enum should be empty so comma-separated filters like 's,t' pass schema validation, got len=%d", len(langProp.Enum))
		}
		if len(langProp.Examples) < 4 {
			t.Errorf("enquire_lexicon language Examples len = %d, want >= 4", len(langProp.Examples))
		}
		speechEnum := enq.Properties["speech"].Enum
		if len(speechEnum) < 50 {
			t.Errorf("enquire_lexicon speech enum len = %d, want >= 50 dataset codes", len(speechEnum))
		}

		phon := buildCheckPhonotacticsInputSchema()
		if phon == nil || len(phon.Properties["language"].Enum) != 6 {
			t.Errorf("check_phonotactics language enum = %v, want 6 Q/S codes", phon.Properties["language"].Enum)
		}

		deriv := buildGetDerivationsInputSchema()
		if got := len(deriv.Properties["direction"].Enum); got != 2 {
			t.Errorf("get_derivations direction enum len = %d, want 2", got)
		}
		graph := buildGetEtymologyGraphInputSchema()
		if got := len(graph.Properties["direction"].Enum); got != 3 {
			t.Errorf("get_etymology_graph direction enum len = %d, want 3", got)
		}
		if got := len(graph.Properties["format"].Enum); got != 3 {
			t.Errorf("get_etymology_graph format enum len = %d, want 3", got)
		}
	})

	t.Run("enquire_lexicon normalizes aliases and rejects invalid filters", func(t *testing.T) {
		_, out, err := enquireLexiconHandler(t.Context(), nil, EnquireLexiconArgs{
			Query:    "namarie",
			Language: "quenya",
		})
		if err != nil || out == nil || out.Count == 0 {
			t.Fatalf("enquireLexiconHandler(namarie, quenya) = (%+v, %v), want >= 1 diacritic-folded match", out, err)
		}

		// Invalid category like legacy "primary" returns actionable IsError.
		res, _, err := enquireLexiconHandler(t.Context(), nil, EnquireLexiconArgs{
			Query:    "star",
			Category: "primary",
		})
		if err != nil || res == nil || !res.IsError {
			t.Errorf("enquireLexiconHandler(category=primary) = (%+v, %v), want IsError=true", res, err)
		}
	})

	t.Run("get_derivations rejects invalid direction", func(t *testing.T) {
		res, _, err := getDerivationsHandler(t.Context(), nil, GetDerivationsArgs{
			ID:        "662130851",
			Direction: "sideways",
		})
		if err != nil || res == nil || !res.IsError {
			t.Errorf("getDerivationsHandler(sideways) = (%+v, %v), want IsError=true", res, err)
		}
	})

	t.Run("all four read tools return structured output on empty results", func(t *testing.T) {
		_, enqOut, err := enquireLexiconHandler(t.Context(), nil, EnquireLexiconArgs{Query: "zzzz-no-match-999"})
		if err != nil || enqOut == nil || enqOut.Count != 0 || enqOut.Matches == nil {
			t.Errorf("empty enquire_lexicon structured output = (%+v, %v), want non-nil empty Matches", enqOut, err)
		}
		_, detOut, err := getWordDetailsHandler(t.Context(), nil, GetWordDetailsArgs{ID: "nonexistent-id-999"})
		if err != nil || detOut == nil || detOut.Found {
			t.Errorf("missing get_word_details structured output = (%+v, %v), want Found=false", detOut, err)
		}
		_, derOut, err := getDerivationsHandler(t.Context(), nil, GetDerivationsArgs{ID: "nonexistent-id-999", Direction: "ancestors"})
		if err != nil || derOut == nil || derOut.Count != 0 || derOut.Results == nil {
			t.Errorf("empty get_derivations structured output = (%+v, %v), want non-nil empty Results", derOut, err)
		}
		_, ancOut, err := getRootAnchorsHandler(t.Context(), nil, GetRootAnchorsArgs{ID: "nonexistent-id-999"})
		if err != nil || ancOut == nil || ancOut.Count != 0 || ancOut.Anchors == nil {
			t.Errorf("empty get_root_anchors structured output = (%+v, %v), want non-nil empty Anchors", ancOut, err)
		}
	})
}

func TestMCPPayloadSizes_SlimResponses(t *testing.T) {
	if lexiconIndex == nil {
		rawBytes, err := data.GetJSONL()
		if err != nil {
			t.Fatalf("data.GetJSONL() failed: %v", err)
		}
		lexiconIndex, err = index.NewIndex(rawBytes)
		if err != nil {
			t.Fatalf("index.NewIndex() failed: %v", err)
		}
	}

	t.Run("enquire_lexicon star ranks primary elen near top and stays under 35 KB total", func(t *testing.T) {
		res, out, err := enquireLexiconHandler(t.Context(), nil, EnquireLexiconArgs{Query: "star"})
		if err != nil || out == nil || out.Count == 0 {
			t.Fatalf("enquireLexiconHandler(star) failed: out=%+v err=%v", out, err)
		}
		foundElen := false
		for i := range min(10, len(out.Matches)) {
			if strings.EqualFold(out.Matches[i].Word, "elen") && out.Matches[i].Language == "q" {
				foundElen = true
				break
			}
		}
		if !foundElen {
			t.Errorf("expected Quenya 'elen' in top 10 ranked results for 'star', got top 5: %+v", out.Matches[:min(5, len(out.Matches))])
		}

		textBytes := len(res.Content[0].(*mcp.TextContent).Text)
		structBytes, _ := json.Marshal(out)
		totalBytes := textBytes + len(structBytes)
		t.Logf("enquire_lexicon(star) default limit=%d payload: text=%d B, structured=%d B, total=%d B (was ~767 KB)", out.Count, textBytes, len(structBytes), totalBytes)
		if out.Count != defaultSearchLimit {
			t.Errorf("enquire_lexicon(star) default Count = %d, want %d", out.Count, defaultSearchLimit)
		}
		if totalBytes > 6_000 {
			t.Errorf("enquire_lexicon(star) default total payload = %d B, want <= 6000 B", totalBytes)
		}

		// Custom limit and max clamp (100 -> 50)
		_, out5, err := enquireLexiconHandler(t.Context(), nil, EnquireLexiconArgs{Query: "star", Limit: 5})
		if err != nil || out5 == nil || out5.Count != 5 || out5.Total <= 50 {
			t.Errorf("enquire_lexicon(star, limit=5) = (count=%v, total=%v, err=%v), want count=5 total>50", out5.Count, out5.Total, err)
		}
		_, outMax, err := enquireLexiconHandler(t.Context(), nil, EnquireLexiconArgs{Query: "star", Limit: 100})
		if err != nil || outMax == nil || outMax.Count != maxSearchLimit {
			t.Errorf("enquire_lexicon(star, limit=100) = (count=%v, err=%v), want clamped %d", outMax.Count, err, maxSearchLimit)
		}
	})

	t.Run("get_word_details keeps text concise (< 1 KiB) for MCP 2026-07-28 clients while preserving full structured notes", func(t *testing.T) {
		var heavyID string
		for id, w := range lexiconIndex.Words {
			if w.Notes != "" && w.NotesCleaned != "" && len(w.NotesCleaned) > 5000 {
				heavyID = id
				break
			}
		}
		if heavyID == "" {
			t.Skip("no entry with notes_cleaned > 5000 bytes")
		}

		// Legacy / non-2026-07-28 client still receives full notes in text.
		legacyRes, legacyOut, err := getWordDetailsHandler(t.Context(), nil, GetWordDetailsArgs{ID: heavyID})
		if err != nil || legacyOut == nil || !legacyOut.Found || legacyOut.Word == nil {
			t.Fatalf("getWordDetailsHandler(%s) legacy failed: %v", heavyID, err)
		}
		if legacyOut.Word.Notes != "" {
			t.Errorf("WordDetail.Notes should be omitted when NotesCleaned is populated (got %d bytes)", len(legacyOut.Word.Notes))
		}
		legacyText := legacyRes.Content[0].(*mcp.TextContent).Text
		if strings.Contains(legacyText, "```json") {
			t.Errorf("get_word_details TextContent should not duplicate JSON block")
		}
		if !strings.Contains(legacyText, legacyOut.Word.NotesCleaned) {
			t.Errorf("legacy client should still receive full notes_cleaned in TextContent")
		}

		// MCP 2026-07-28 client gets concise text (<= 1 KiB) + full verbatim structuredContent.
		v26Req := &mcp.CallToolRequest{
			Extra: &mcp.RequestExtra{
				Header: http.Header{"Mcp-Protocol-Version": []string{"2026-07-28"}},
			},
		}
		v26Res, v26Out, err := getWordDetailsHandler(t.Context(), v26Req, GetWordDetailsArgs{ID: heavyID})
		if err != nil || v26Out == nil || !v26Out.Found || v26Out.Word == nil {
			t.Fatalf("getWordDetailsHandler(%s) v26 failed: %v", heavyID, err)
		}
		v26Text := v26Res.Content[0].(*mcp.TextContent).Text
		if len(v26Text) > 1024 {
			t.Errorf("MCP 2026-07-28 get_word_details text = %d B, want <= 1024 B (avoids dual-emit duplication)", len(v26Text))
		}
		if v26Out.Word.NotesCleaned != legacyOut.Word.NotesCleaned {
			t.Errorf("MCP 2026-07-28 structuredContent.word.notes_cleaned was altered/truncated")
		}
		t.Logf("get_word_details(%s) v26: text=%d B, notes_cleaned=%d B (no 2x duplication)", heavyID, len(v26Text), len(v26Out.Word.NotesCleaned))
	})

	t.Run("get_etymology_graph format=dot omits full graph struct", func(t *testing.T) {
		res, out, err := getEtymologyGraphHandler(t.Context(), nil, GetEtymologyGraphArgs{
			IDs:       []string{"662130851", "1583596137"},
			Direction: "ancestors",
			MaxDepth:  3,
			Format:    "dot",
		})
		if err != nil || out == nil {
			t.Fatalf("getEtymologyGraphHandler(dot) failed: %v", err)
		}
		if out.Graph != nil {
			t.Errorf("get_etymology_graph(format=dot) populated Graph (%d nodes), want nil", len(out.Graph.Nodes))
		}
		if !strings.Contains(out.DOT, "digraph etymology_lineage") {
			t.Errorf("get_etymology_graph(format=dot) missing DOT content")
		}
		if strings.Contains(res.Content[0].(*mcp.TextContent).Text, "```json") {
			t.Errorf("get_etymology_graph(format=dot) TextContent should not include JSON")
		}
	})
}

func TestCORSMiddlewareAndOAuthMetadata(t *testing.T) {
	t.Run("preflight OPTIONS returns 204 with MCP/OAuth headers", func(t *testing.T) {
		called := false
		h := corsMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			called = true
			w.WriteHeader(http.StatusOK)
		}))
		req := httptest.NewRequest(http.MethodOptions, "/api/oauth/token", nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)

		if w.Code != http.StatusNoContent {
			t.Fatalf("OPTIONS /api/oauth/token = %d, want 204", w.Code)
		}
		if called {
			t.Error("OPTIONS preflight should not invoke inner handler")
		}
		if got := w.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Errorf("Access-Control-Allow-Origin = %q, want *", got)
		}
		if got := w.Header().Get("Access-Control-Expose-Headers"); !strings.Contains(got, "WWW-Authenticate") || !strings.Contains(got, "Mcp-Session-Id") {
			t.Errorf("Access-Control-Expose-Headers = %q, want WWW-Authenticate and Mcp-Session-Id", got)
		}
	})

	t.Run("RFC 8414 advertises refresh_token and honors OAUTH_AUTHORIZATION_ENDPOINT", func(t *testing.T) {
		t.Setenv("OAUTH_AUTHORIZATION_ENDPOINT", "https://auth.example.com/consent")
		req := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil)
		req.Host = "mcp.example.com"
		w := httptest.NewRecorder()
		handleOAuthDiscovery(w, req)

		var meta map[string]any
		if err := json.NewDecoder(w.Body).Decode(&meta); err != nil {
			t.Fatalf("decode AS metadata: %v", err)
		}
		if meta["authorization_endpoint"] != "https://auth.example.com/consent" {
			t.Errorf("authorization_endpoint = %v, want https://auth.example.com/consent", meta["authorization_endpoint"])
		}
		grants, _ := meta["grant_types_supported"].([]any)
		hasRefresh := false
		for _, g := range grants {
			if g == "refresh_token" {
				hasRefresh = true
			}
		}
		if !hasRefresh {
			t.Errorf("grant_types_supported = %v, want refresh_token included", grants)
		}
	})

	t.Run("RFC 9728 PRM scopes match resource path (/mcp vs /a2a vs bare)", func(t *testing.T) {
		cases := []struct {
			path      string
			wantScope string
		}{
			{"/.well-known/oauth-protected-resource", "agent:invoke"},
			{"/.well-known/oauth-protected-resource/mcp", "audio:generate"},
			{"/.well-known/oauth-protected-resource/a2a", "skill:neologism"},
		}
		for _, tc := range cases {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			req.Host = "candir.mithlond.com"
			w := httptest.NewRecorder()
			handleProtectedResourceMetadata(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("GET %s = %d, want 200", tc.path, w.Code)
			}
			if !strings.Contains(w.Body.String(), tc.wantScope) {
				t.Errorf("GET %s body missing expected scope %q: %s", tc.path, tc.wantScope, w.Body.String())
			}
		}
	})
}

func TestAgentCardResource_UsesContextBaseURL(t *testing.T) {
	if lexiconIndex == nil {
		rawBytes, err := data.GetJSONL()
		if err != nil {
			t.Fatalf("data.GetJSONL() failed: %v", err)
		}
		lexiconIndex, err = index.NewIndex(rawBytes)
		if err != nil {
			t.Fatalf("index.NewIndex() failed: %v", err)
		}
	}

	server := createMCPServer()
	mux := http.NewServeMux()
	mux.Handle("/mcp", oauthMiddleware(transport.NewMultiplexer(func(*http.Request) *mcp.Server { return server }, nil)))

	tok := makeTestToken(jwt.SigningMethodHS256, jwtSigningKey, jwt.MapClaims{
		"sub":    "card-tester",
		"type":   "access",
		"scopes": []string{"lexicon:read"},
		"exp":    time.Now().Add(time.Hour).Unix(),
	})

	body := `{"jsonrpc":"2.0","id":1,"method":"resources/read","params":{"uri":"eldamo://agent-card"}}`
	req := httptest.NewRequest(http.MethodPost, "https://staging.example.com/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+tok)

	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("resources/read eldamo://agent-card = %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "https://staging.example.com/a2a") {
		t.Errorf("eldamo://agent-card did not derive base URL from request context: %s", w.Body.String())
	}
}

func TestEnquireLexicon_IncludeNeoPaginationAndRegex(t *testing.T) {
	if lexiconIndex == nil {
		rawBytes, err := data.GetJSONL()
		if err != nil {
			t.Fatalf("data.GetJSONL() failed: %v", err)
		}
		lexiconIndex, err = index.NewIndex(rawBytes)
		if err != nil {
			t.Fatalf("index.NewIndex() failed: %v", err)
		}
	}

	t.Run("include_neo surfaces both Q. Cemendur and NQ. cemendur", func(t *testing.T) {
		_, strictOut, err := enquireLexiconHandler(t.Context(), nil, EnquireLexiconArgs{
			Query:    "cemendur",
			Language: "quenya",
		})
		if err != nil || strictOut == nil {
			t.Fatalf("strict enquire_lexicon failed: %v", err)
		}
		for _, m := range strictOut.Matches {
			if m.Language == "nq" {
				t.Errorf("strict quenya returned nq entry %s", m.ID)
			}
		}

		_, neoOut, err := enquireLexiconHandler(t.Context(), nil, EnquireLexiconArgs{
			Query:      "cemendur",
			Language:   "quenya",
			IncludeNeo: true,
		})
		if err != nil || neoOut == nil {
			t.Fatalf("include_neo enquire_lexicon failed: %v", err)
		}
		var sawQ, sawNQ bool
		for _, m := range neoOut.Matches {
			if m.ID == "1006418195" {
				sawQ = true
			}
			if m.ID == "162356279" {
				sawNQ = true
			}
		}
		if !sawQ || !sawNQ {
			t.Errorf("include_neo expected both Q. Cemendur and NQ. cemendur; sawQ=%v sawNQ=%v", sawQ, sawNQ)
		}
	})

	t.Run("offset pagination advances cleanly past first page", func(t *testing.T) {
		_, p1, err := enquireLexiconHandler(t.Context(), nil, EnquireLexiconArgs{
			Query: "star",
			Limit: 5,
		})
		if err != nil || p1 == nil {
			t.Fatalf("page 1 failed: %v", err)
		}
		if p1.Count != 5 || !p1.HasMore || p1.Offset != 0 {
			t.Fatalf("page 1 metadata = total:%d count:%d offset:%d has_more:%v", p1.Total, p1.Count, p1.Offset, p1.HasMore)
		}

		_, p2, err := enquireLexiconHandler(t.Context(), nil, EnquireLexiconArgs{
			Query:  "star",
			Limit:  5,
			Offset: 5,
		})
		if err != nil || p2 == nil {
			t.Fatalf("page 2 failed: %v", err)
		}
		if p2.Count != 5 || p2.Offset != 5 || p2.Total != p1.Total {
			t.Fatalf("page 2 metadata = total:%d count:%d offset:%d", p2.Total, p2.Count, p2.Offset)
		}
		if p2.Matches[0].ID == p1.Matches[0].ID {
			t.Errorf("page 2 overlapped page 1 first ID %s", p1.Matches[0].ID)
		}

		negRes, _, err := enquireLexiconHandler(t.Context(), nil, EnquireLexiconArgs{
			Query:  "star",
			Offset: -1,
		})
		if err != nil || !negRes.IsError {
			t.Errorf("expected IsError=true for negative offset, got res=%+v err=%v", negRes, err)
		}
	})

	t.Run("regex notes search returns match_snippet and rejects invalid syntax", func(t *testing.T) {
		_, out, err := enquireLexiconHandler(t.Context(), nil, EnquireLexiconArgs{
			Query:    `\[sr\]`,
			SearchIn: "notes",
			Regex:    true,
			Limit:    5,
		})
		if err != nil || out == nil {
			t.Fatalf("regex notes search failed: %v", err)
		}
		if out.Count == 0 || out.Matches[0].MatchSnippet == "" {
			t.Errorf("expected regex notes match with snippet, got count=%d", out.Count)
		}

		badRes, _, err := enquireLexiconHandler(t.Context(), nil, EnquireLexiconArgs{
			Query: "[unclosed",
			Regex: true,
		})
		if err != nil || !badRes.IsError {
			t.Errorf("expected IsError=true for invalid regex, got res=%+v err=%v", badRes, err)
		}
	})

	t.Run("input schema advertises search_in enum and q,nq language alias", func(t *testing.T) {
		s := buildEnquireLexiconInputSchema()
		if s == nil || s.Properties["search_in"] == nil || len(s.Properties["search_in"].Enum) != 3 {
			t.Fatalf("expected search_in enum of length 3 in enquire_lexicon schema")
		}
		if s.Properties["include_neo"] == nil || s.Properties["offset"] == nil || s.Properties["regex"] == nil {
			t.Fatalf("expected include_neo, offset, and regex properties in enquire_lexicon schema")
		}
	})
}

func TestSemanticSearchLexicon_ConditionalAndHandler(t *testing.T) {
	if lexiconIndex == nil {
		rawBytes, err := data.GetJSONL()
		if err != nil {
			t.Fatalf("data.GetJSONL() failed: %v", err)
		}
		lexiconIndex, err = index.NewIndex(rawBytes)
		if err != nil {
			t.Fatalf("index.NewIndex() failed: %v", err)
		}
	}

	origVI, origEmb := vectorIndex, queryEmbedder
	t.Cleanup(func() {
		vectorIndex, queryEmbedder = origVI, origEmb
	})

	t.Run("self-hides and rejects calls when unconfigured", func(t *testing.T) {
		vectorIndex, queryEmbedder = nil, nil
		if semanticSearchEnabled() {
			t.Fatal("expected semanticSearchEnabled()=false when unconfigured")
		}
		res, _, err := semanticSearchLexiconHandler(t.Context(), nil, SemanticSearchArgs{Query: "starlight"})
		if err != nil || !res.IsError {
			t.Errorf("expected IsError=true when unconfigured, got res=%+v err=%v", res, err)
		}
	})

	t.Run("returns ranked hybrid matches with similarity and concise v26 text", func(t *testing.T) {
		var buf bytes.Buffer
		ids := []uint64{1319998893, 4063999805} // Q. elen (star), Q. calma (lamp)
		raw := []float32{
			0.99, 0.05, 0, 0, // elen
			0.10, 0.99, 0, 0, // calma
		}
		if err := index.WriteVectorIndexGzip(&buf, index.VectorMeta{
			EldamoVersion:  "0.8.14",
			EmbeddingModel: "gemini-embedding-2",
		}, index.QuantInt8, 4, ids, raw); err != nil {
			t.Fatalf("WriteVectorIndexGzip failed: %v", err)
		}
		vi, err := index.LoadVectorIndexGzip(bytes.NewReader(buf.Bytes()))
		if err != nil {
			t.Fatalf("LoadVectorIndexGzip failed: %v", err)
		}
		vectorIndex = vi
		queryEmbedder = newCachedQueryEmbedder(&countingEmbedder{vec: []float32{1, 0, 0, 0}}, 16)

		if !semanticSearchEnabled() {
			t.Fatal("expected semanticSearchEnabled()=true")
		}

		// Pure semantic mode against our 2-vector synthetic index returns exact 2 matches with Q. elen first.
		res, out, err := semanticSearchLexiconHandler(t.Context(), nil, SemanticSearchArgs{
			Query:  "silver starlight",
			Hybrid: boolPtr(false),
			Limit:  5,
		})
		if err != nil || out == nil || res.IsError {
			t.Fatalf("semanticSearchLexiconHandler(pure) failed: res=%+v err=%v", res, err)
		}
		if out.Count != 2 || out.Matches[0].ID != "1319998893" || out.Matches[0].Similarity < 0.9 {
			t.Errorf("unexpected pure semantic output: count=%d first=%+v", out.Count, out.Matches[0])
		}

		// Default hybrid RRF mode fuses keyword matches ("star") with vector hits and still ranks Q. elen #1.
		hRes, hOut, err := semanticSearchLexiconHandler(t.Context(), nil, SemanticSearchArgs{
			Query: "star",
			Limit: 5,
		})
		if err != nil || hOut == nil || hRes.IsError {
			t.Fatalf("semanticSearchLexiconHandler(hybrid) failed: res=%+v err=%v", hRes, err)
		}
		if !hOut.Hybrid || hOut.Count == 0 || hOut.Matches[0].ID != "1319998893" {
			t.Errorf("unexpected hybrid semantic output: hybrid=%v count=%d first=%+v", hOut.Hybrid, hOut.Count, hOut.Matches[0])
		}
	})
}

func TestBatchB_CognatesBatchDetailsAndPhoneticRules(t *testing.T) {
	if lexiconIndex == nil {
		rawBytes, err := data.GetJSONL()
		if err != nil {
			t.Fatalf("data.GetJSONL() failed: %v", err)
		}
		lexiconIndex, err = index.NewIndex(rawBytes)
		if err != nil {
			t.Fatalf("index.NewIndex() failed: %v", err)
		}
	}

	t.Run("get_cognates finds S. cair for Q. cirya¹", func(t *testing.T) {
		res, out, err := getCognatesHandler(t.Context(), nil, GetCognatesArgs{
			ID:       "2977430193", // Q. cirya¹
			Language: "s",
		})
		if err != nil || out == nil || res.IsError {
			t.Fatalf("getCognatesHandler failed: res=%+v err=%v", res, err)
		}
		if !out.Found || out.Total == 0 {
			t.Fatalf("expected cognates for Q. cirya¹, got %+v", out)
		}
		foundCair := false
		for _, g := range out.Groups {
			for _, e := range g.Entries {
				if e.ID == "1507132685" {
					foundCair = true
				}
			}
		}
		if !foundCair {
			t.Errorf("get_cognates(Q. cirya¹, s) did not include S. cair (1507132685)")
		}
	})

	t.Run("batch_get_word_details supports fields mask, missing IDs, and max-20 cap", func(t *testing.T) {
		res, out, err := batchGetWordDetailsHandler(t.Context(), nil, BatchGetWordDetailsArgs{
			IDs:    []string{"1006418195", "162356279", "does-not-exist", "1006418195"},
			Fields: []string{"word", "language", "gloss", "elements"},
		})
		if err != nil || out == nil || res.IsError {
			t.Fatalf("batchGetWordDetailsHandler failed: res=%+v err=%v", res, err)
		}
		if out.Requested != 3 || out.FoundCount != 2 || len(out.MissingIDs) != 1 || out.MissingIDs[0] != "does-not-exist" {
			t.Fatalf("unexpected batch counts: %+v", out)
		}
		if _, hasNotes := out.Words[0]["notes_cleaned"]; hasNotes {
			t.Error("fields mask should have omitted notes_cleaned")
		}
		if out.Words[0]["id"] != "1006418195" || out.Words[0]["word"] != "Cemendur" {
			t.Errorf("unexpected masked entry[0]: %+v", out.Words[0])
		}

		// Invalid field rejected cleanly.
		badField, _, err := batchGetWordDetailsHandler(t.Context(), nil, BatchGetWordDetailsArgs{
			IDs:    []string{"1006418195"},
			Fields: []string{"nonexistent_field"},
		})
		if err != nil || !badField.IsError {
			t.Errorf("expected IsError=true for invalid field mask")
		}

		// > 20 IDs rejected cleanly.
		many := make([]string, 21)
		for i := range many {
			many[i] = fmt.Sprintf("id-%d", i)
		}
		tooMany, _, err := batchGetWordDetailsHandler(t.Context(), nil, BatchGetWordDetailsArgs{IDs: many})
		if err != nil || !tooMany.IsError {
			t.Errorf("expected IsError=true for >20 IDs")
		}
	})

	t.Run("search_phonetic_rules resolves sr->ss and rejects invalid context", func(t *testing.T) {
		res, out, err := searchPhoneticRulesHandler(t.Context(), nil, SearchPhoneticRulesArgs{
			From: "sr",
			To:   "ss",
		})
		if err != nil || out == nil || res.IsError {
			t.Fatalf("searchPhoneticRulesHandler failed: res=%+v err=%v", res, err)
		}
		if out.Count == 0 || out.Rules[0].ID != "1606156545" {
			t.Errorf("expected aq [sr] became [ss] (1606156545) first, got %+v", out.Rules)
		}

		badCtx, _, err := searchPhoneticRulesHandler(t.Context(), nil, SearchPhoneticRulesArgs{Context: "invalid"})
		if err != nil || !badCtx.IsError {
			t.Errorf("expected IsError=true for invalid context")
		}
	})
}

func TestBatchC_CheckPhonotactics_IPAOnly_AndCommaLanguageSchema(t *testing.T) {
	if lexiconIndex == nil {
		rawBytes, err := data.GetJSONL()
		if err != nil {
			t.Fatalf("data.GetJSONL() failed: %v", err)
		}
		lexiconIndex, err = index.NewIndex(rawBytes)
		if err != nil {
			t.Fatalf("index.NewIndex() failed: %v", err)
		}
	}

	t.Run("comma-separated language filters pass full MCP server schema validation", func(t *testing.T) {
		ctx := t.Context()
		srv := createMCPServer()
		client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
		ct, st := mcp.NewInMemoryTransports()
		if _, err := srv.Connect(ctx, st, nil); err != nil {
			t.Fatalf("srv.Connect failed: %v", err)
		}
		cs, err := client.Connect(ctx, ct, nil)
		if err != nil {
			t.Fatalf("client.Connect failed: %v", err)
		}
		defer func() { _ = cs.Close() }()

		// Previously rejected by flat Enum: language="s,ns,t,ad" on get_cognates (k12.11).
		cogRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name: "get_cognates",
			Arguments: map[string]any{
				"id":       "2977430193",
				"language": "s,ns,t,ad",
			},
		})
		if err != nil {
			t.Fatalf("CallTool(get_cognates, language=s,ns,t,ad) failed: %v", err)
		}
		if cogRes.IsError {
			t.Fatalf("CallTool(get_cognates, language=s,ns,t,ad) returned IsError: %+v", cogRes.Content)
		}

		// Previously rejected by flat Enum: language="q,aq" on search_phonetic_rules.
		ruleRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name: "search_phonetic_rules",
			Arguments: map[string]any{
				"from":     "sr",
				"to":       "ss",
				"language": "q,aq",
			},
		})
		if err != nil {
			t.Fatalf("CallTool(search_phonetic_rules, language=q,aq) failed: %v", err)
		}
		if ruleRes.IsError {
			t.Fatalf("CallTool(search_phonetic_rules, language=q,aq) returned IsError: %+v", ruleRes.Content)
		}

		// Also verify check_phonotactics works end-to-end through CallTool.
		phonRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name: "check_phonotactics",
			Arguments: map[string]any{
				"word":     "cirdant",
				"language": "s",
				"elements": []string{"cair", "dant"},
			},
		})
		if err != nil {
			t.Fatalf("CallTool(check_phonotactics) failed: %v", err)
		}
		if phonRes.IsError {
			t.Fatalf("CallTool(check_phonotactics) returned IsError: %+v", phonRes.Content)
		}
		txt := phonRes.Content[0].(*mcp.TextContent).Text
		if !strings.Contains(txt, "s_compound_lenition") {
			t.Errorf("expected s_compound_lenition in check_phonotactics output:\n%s", txt)
		}
	})

	t.Run("check_phonotactics handler catches Quenya TaN-RuSeL violations and lexicon collisions", func(t *testing.T) {
		res, rep, err := checkPhonotacticsHandler(t.Context(), nil, CheckPhonotacticsArgs{
			Word:     "calmak",
			Language: "q",
		})
		if err != nil || rep == nil || res.IsError {
			t.Fatalf("checkPhonotacticsHandler(calmak) failed: res=%+v err=%v", res, err)
		}
		if rep.Valid || len(rep.Violations) == 0 {
			t.Errorf("expected invalid Quenya coinage 'calmak', got %+v", rep)
		}
		if rep.IPA == "" || rep.Syllables == "" || rep.Stress == "" {
			t.Errorf("expected non-empty IPA/Syllables/Stress, got %+v", rep)
		}

		// Unsupported language returns IsError=true cleanly.
		badRes, _, err := checkPhonotacticsHandler(t.Context(), nil, CheckPhonotacticsArgs{
			Word:     "ash",
			Language: "bs",
		})
		if err != nil || !badRes.IsError {
			t.Errorf("expected IsError=true for unsupported language 'bs'")
		}
	})

	t.Run("render_elvish_audio ipa_only succeeds offline without hitting TTS backend", func(t *testing.T) {
		called := false
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			called = true
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer ts.Close()

		// Works even when ELVISH_TTS_URL is unset or backed by a 503 outage.
		t.Setenv("ELVISH_TTS_URL", "")
		readerCtx := context.WithValue(t.Context(), claimsKey, jwt.MapClaims{
			"sub":    "reader-only",
			"scopes": []any{"lexicon:read"},
		})

		res, out, err := renderElvishAudioHandler(readerCtx, nil, RenderElvishAudioArgs{
			Text:     "Namárië",
			Language: "q",
			IPAOnly:  true,
		})
		if err != nil || res.IsError || out == nil {
			t.Fatalf("renderElvishAudioHandler(ipa_only) failed: res=%+v err=%v", res, err)
		}
		if called {
			t.Fatal("ipa_only mode unexpectedly contacted remote TTS backend")
		}
		if out.Source != "local_g2p" || out.AudioURL != "" {
			t.Errorf("unexpected ipa_only metadata: source=%q audio_url=%q", out.Source, out.AudioURL)
		}
		if out.CanonicalPhonemes != "naˈmaːriɛ" || out.Phonemes != "naˈmaːɾiɛ" || out.Syllables != "na.MÁ.ri.ë" {
			t.Errorf("unexpected ipa_only output: %+v", out)
		}
		if !strings.Contains(out.Stress, "penult") {
			t.Errorf("expected penult stress description, got %q", out.Stress)
		}

		// Missing claims still rejected.
		noClaimsRes, _, err := renderElvishAudioHandler(t.Context(), nil, RenderElvishAudioArgs{
			Text:    "Elen",
			IPAOnly: true,
		})
		if err != nil || !noClaimsRes.IsError {
			t.Errorf("expected IsError=true when claims missing for ipa_only")
		}

		// Remote 503 on normal mode surfaces ipa_only hint.
		t.Setenv("ELVISH_TTS_URL", ts.URL)
		audioCtx := context.WithValue(t.Context(), claimsKey, bypassClaims)
		_, _, err503 := renderElvishAudioHandler(audioCtx, nil, RenderElvishAudioArgs{
			Text: "Elen",
		})
		if err503 == nil || !strings.Contains(err503.Error(), "ipa_only=true") {
			t.Errorf("expected 503 error to include ipa_only=true hint, got %v", err503)
		}
	})

	t.Run("get_morphological_paradigm returns attested inflections and deterministic forms", func(t *testing.T) {
		res, p, err := getMorphologicalParadigmHandler(t.Context(), nil, GetMorphologicalParadigmArgs{
			ID: "1507132685", // S. cair
		})
		if err != nil || p == nil || res.IsError {
			t.Fatalf("getMorphologicalParadigmHandler(cair) failed: res=%+v err=%v", res, err)
		}
		if !p.Found || p.TotalAttested < 2 {
			t.Errorf("expected attested inflections for S. cair, got %+v", p)
		}
		txt := res.Content[0].(*mcp.TextContent).Text
		for _, want := range []string{"cîr", "ciriath", "gair"} {
			if !strings.Contains(txt, want) {
				t.Errorf("paradigm text missing %q:\n%s", want, txt)
			}
		}

		// Candidate coinage with oblique stem.
		candRes, candP, err := getMorphologicalParadigmHandler(t.Context(), nil, GetMorphologicalParadigmArgs{
			Word:     "reston",
			Language: "q",
			Speech:   "n",
			Stem:     "restond-",
		})
		if err != nil || candP == nil || candRes.IsError {
			t.Fatalf("getMorphologicalParadigmHandler(reston) failed: res=%+v err=%v", candRes, err)
		}
		if !strings.Contains(candRes.Content[0].(*mcp.TextContent).Text, "restondi") {
			t.Errorf("expected restondi in candidate paradigm text:\n%s", candRes.Content[0].(*mcp.TextContent).Text)
		}
	})

	t.Run("get_etymology_graph format=dot omits full graph and stays concise for structured-first clients", func(t *testing.T) {
		res, out, err := getEtymologyGraphHandler(t.Context(), nil, GetEtymologyGraphArgs{
			IDs:       []string{"662130851", "1583596137"},
			Direction: "ancestors",
			MaxDepth:  3,
			Format:    "dot",
		})
		if err != nil || out == nil || res.IsError {
			t.Fatalf("getEtymologyGraphHandler(dot) failed: res=%+v err=%v", res, err)
		}
		if out.Graph != nil {
			t.Errorf("format='dot' unexpectedly populated structuredContent.graph (%d nodes)", len(out.Graph.Nodes))
		}
		if !strings.Contains(out.DOT, "digraph etymology_lineage") {
			t.Errorf("format='dot' missing DOT output: %q", out.DOT)
		}
	})

	t.Run("runStdioMCPServer serves full MCP tool surface over non-HTTP transport", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		ct, st := mcp.NewInMemoryTransports()
		done := make(chan error, 1)
		go func() {
			done <- runStdioMCPServer(ctx, st)
		}()

		client := mcp.NewClient(&mcp.Implementation{Name: "claude-desktop-test", Version: "1.0.0"}, nil)
		cs, err := client.Connect(ctx, ct, nil)
		if err != nil {
			t.Fatalf("stdio client.Connect failed: %v", err)
		}
		tools, err := cs.ListTools(ctx, nil)
		if err != nil || len(tools.Tools) < 10 {
			t.Fatalf("stdio ListTools = (%d, %v), want >= 10 tools", len(tools.Tools), err)
		}
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name:      "enquire_lexicon",
			Arguments: map[string]any{"query": "elen", "language": "q", "limit": 5},
		})
		if err != nil || res.IsError {
			t.Fatalf("stdio CallTool(enquire_lexicon) failed: res=%+v err=%v", res, err)
		}
		_ = cs.Close()
		cancel()
		if runErr := <-done; runErr != nil && !errors.Is(runErr, context.Canceled) {
			t.Errorf("runStdioMCPServer returned unexpected error: %v", runErr)
		}
	})
}
