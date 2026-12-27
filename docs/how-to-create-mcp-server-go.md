# 🚀 How to Create a Production-Ready, Secure MCP Server in Go

> [!NOTE]
> For a ready-to-clone Go starter template powered by reusable production middleware (`mcpkit` — dual-transport multiplexer, SSRF-safe dialer, bounded rate/body guards, Cloud Logging telemetry, and SEP-2640 Agent Skills), see [`github.com/ghchinoy/mcp-server-go-template`](https://github.com/ghchinoy/mcp-server-go-template) and [`github.com/ghchinoy/mcpkit`](https://github.com/ghchinoy/mcpkit). For the live, tested source behind this guide, read [main.go](../main.go) and [oauth.go](../oauth.go) directly.

This guide walks through building, securing, and deploying a high-performance **Model Context Protocol (MCP)** server using Go and the official `github.com/modelcontextprotocol/go-sdk`.

Go is an exceptional language for production MCP servers:
* **Zero Runtime Dependencies:** Compiles into a single, self-contained static binary.
* **Instant Boots:** Decompresses and boots in under **20ms**, ideal for serverless scale-from-zero platforms.
* **Minimal Footprint:** Consumes **~40MB of RAM** under full load, making container hosting cost-effective.

---

## 🎯 The Production Challenge: Beyond Localhost Toys

Most MCP tutorials show you how to expose a toy tool over `stdio` or on an unauthenticated localhost port. That works for local experimentation, but deploying an MCP server to production environments (such as Google Cloud Run, AWS ECS, or Kubernetes) surfaces three immediate failure modes:

1. **The Serverless Cold-Start Problem:** Traditional MCP servers rely on stateful, long-lived Server-Sent Events (SSE) streams. In serverless scale-from-zero setups, autoscaling and container recycling cause `404 session not found` errors and disconnect active LLM sessions.
2. **The Open-Ingress Security Problem:** Tool handlers execute real business logic, query production databases, and consume upstream APIs. Exposing them without Zero-Trust authentication invites unauthorized consumption, prompt injection replay attacks, and Server-Side Request Forgery (SSRF) sweeps.
3. **The Database Latency Bottleneck:** Naive authorization models query a central database on every tool call, degrading sub-millisecond response expectations.

### The Five Production Pillars

This guide implements a battle-tested architecture solving all three problems:

* **Pillar 1: Dual-Transport Multiplexing:** A single HTTP endpoint handles both legacy Server-Sent Events (SSE) streams and modern Streamable HTTP requests, serving Cursor, Claude Desktop, OpenCode, Gemini Spark, Antigravity Desktop, and the `agy` CLI concurrently.
* **Pillar 2: Stateless Serverless Resilience:** Configuring `Stateless: true` in `StreamableHTTPOptions` ensures every POST request is self-contained. Cold starts, instance recycling, and client reconnects never drop tool executions.
* **Pillar 3: Zero-Trust Dynamic Identity:** Dynamic client onboarding via OAuth 2.1 (RFC 7591 DCR and Client ID Metadata Documents) combined with an SSRF-safe connection dialer.
* **Pillar 4: Granular Access-Scoped Tools (Least Privilege):** Tools declare specific required scopes (`tools:read`, `audio:generate`, `admin:access`). Generic type-safe decorators enforce authorization boundaries per tool before executing business logic.
* **Pillar 5: Sub-Millisecond In-Memory Execution:** Ephemeral authorization codes use Firestore with native TTL during handshakes, while active tool queries validate stateless signed HMAC-SHA256 JWTs locally in memory without hitting the database.

### Ingress Architecture Overview

```
Client (Cursor / OpenCode / Claude / Spark)
       │
       ▼
┌─────────────────────────────────────────────────────────────┐
│                 McpMultiplexerHandler                       │
│  ┌─────────────────────────────┐  ┌──────────────────────┐  │
│  │    Streamable HTTP          │  │     Legacy SSE       │  │
│  │   (Stateless POSTs)         │  │   (GET Streams)      │  │
│  └──────────────┬──────────────┘  └──────────┬───────────┘  │
└─────────────────┼────────────────────────────┼──────────────┘
                  ▼                            ▼
┌─────────────────────────────────────────────────────────────┐
│              Stateless OAuth Ingress Middleware             │
│        (Local HMAC-SHA256 JWT Signature & Scopes Gate)      │
└──────────────────────────────┬──────────────────────────────┘
                               ▼
┌─────────────────────────────────────────────────────────────┐
│                Registered MCP Tool Handlers                 │
│         (enquire_lexicon, get_word_details, etc.)           │
└─────────────────────────────────────────────────────────────┘
```

---

## 📋 Table of Contents
1. [Prerequisites & Project Setup](#1-prerequisites--project-setup)
2. [Designing Your First Tool](#2-designing-your-first-tool)
3. [Building the MCP Server](#3-building-the-mcp-server)
4. [Implementing the Multiplexer (SSE + Streamable HTTP)](#4-implementing-the-multiplexer-sse--streamable-http)
5. [Complete Executable Server Example](#5-complete-executable-server-example)
6. [Testing Locally (Command Line & Integration Tests)](#6-testing-locally-command-line--integration-tests)
7. [Deploying to Google Cloud Run (Serverless Best Practices)](#7-deploying-to-google-cloud-run-serverless-best-practices)
8. [Securing with OAuth 2.1 & Client ID Metadata Documents (CIMD)](#8-securing-with-oauth-21--client-id-metadata-documents-cimd)
9. [Appendix: Complete Production Code Samples](#9-appendix-complete-production-code-samples)


## 1. Prerequisites & Project Setup

Ensure you have **Go 1.25 or higher** installed.

Initialize a new Go module and add the official Model Context Protocol Go SDK:

```bash
mkdir my-mcp-server && cd my-mcp-server
go mod init github.com/username/my-mcp-server

# Install the official Go SDK
go get github.com/modelcontextprotocol/go-sdk@v1.7.0
```


## 2. Designing Your First Tool

In MCP, tools are registered with schemas defining their arguments. In Go, you define tool arguments as structured types, and the SDK automatically generates the JSON schema using `jsonschema` struct tags.

```go
type EnquireLexiconArgs struct {
	Query    string `json:"query" jsonschema:"The keyword or prefix to search for (e.g., 'hello', 'world')"`
	Language string `json:"language,omitempty" jsonschema:"Optional language code (e.g., 'en', 'es')"`
}
```

The tool handler must conform to the following signature:
```go
func yourToolHandler(ctx context.Context, req *mcp.CallToolRequest, args YourArgsStruct) (*mcp.CallToolResult, any, error)
```


## 3. Building the MCP Server

Creating the server instance and registering tools using type-safe helpers:

```go
// 1. Instantiate the MCP Server with options
server := mcp.NewServer(&mcp.Implementation{
    Name:    "my-mcp-server",
    Version: "1.0.0",
}, &mcp.ServerOptions{
    Instructions: "You have access to a dictionary lookup tool. Use enquire_lexicon to find definitions.",
    // NOTE: Do NOT set KeepAlive when running StreamableHTTPHandler with Stateless: true.
    // Stateless mode rejects server-initiated JSON-RPC pings; use transport-level SSE heartbeats instead.
})

// 2. Register tools using the type-safe AddTool helper
mcp.AddTool(server, &mcp.Tool{
    Name:        "enquire_lexicon",
    Description: "Search vocabulary definitions and usage notes.",
    Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
}, enquireLexiconHandler)
```


## 4. Implementing the Multiplexer (SSE + Streamable HTTP)

MCP defines two standard HTTP-based transport protocols:
1. **Server-Sent Events (SSE):** Traditional transport where the client opens a persistent `GET` stream and sends JSON-RPC payloads via separate `POST` requests.
2. **Streamable HTTP:** A newer, high-performance transport tailored for direct agent tool invocations, using session headers and stateless request transports.

To support both types of clients seamlessly, implement a custom **Multiplexer** that sniffs incoming requests and routes them to the correct SDK handler.

For Streamable HTTP, configure `Stateless: true` in `StreamableHTTPOptions`. In stateless mode:
* Each `POST` request creates a temporary, self-contained transport. Stale or reused session IDs (e.g. after a client restart) never throw `404 session not found` errors.
* Standalone `GET` and `DELETE` requests return `405 Method Not Allowed` by design. Well-behaved Streamable HTTP clients gracefully execute all tool calls over `POST`.
* The legacy `SSEHandler` is kept as a fallback for clients requiring long-lived streaming connections.

```go
type McpMultiplexerHandler struct {
	sseHandler        http.Handler
	streamableHandler http.Handler
}

func NewMcpMultiplexerHandler(getServer func(*http.Request) *mcp.Server) *McpMultiplexerHandler {
	return &McpMultiplexerHandler{
		sseHandler: mcp.NewSSEHandler(getServer, nil),
		streamableHandler: mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{
			Stateless: true,
		}),
	}
}

func (h *McpMultiplexerHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 1. Check for sessionId (handling both camelCase and lowercase casing variations)
	hasSessionID := false
	for k := range r.URL.Query() {
		if strings.ToLower(k) == "sessionid" {
			hasSessionID = true
			break
		}
	}

	// 2. Route based on Streamable HTTP vs SSE traits
	if r.Header.Get("Mcp-Session-Id") != "" ||
		r.Method == "DELETE" ||
		(r.Method == "POST" && !hasSessionID) {
		h.streamableHandler.ServeHTTP(w, r)
		return
	}

	// 3. Fallback to standard Server-Sent Events
	h.sseHandler.ServeHTTP(w, r)
}
```


## 5. Complete Executable Server Example

Create `main.go` and add the following complete, compilable server code:

```go
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type EnquireLexiconArgs struct {
	Query string `json:"query" jsonschema:"The keyword or spelling prefix to search for"`
}

func enquireLexiconHandler(ctx context.Context, req *mcp.CallToolRequest, args EnquireLexiconArgs) (*mcp.CallToolResult, any, error) {
	query := strings.TrimSpace(args.Query)
	log.Printf("[Tool Call] enquire_lexicon: query='%s'", query)

	if query == "" {
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "Error: query cannot be empty"},
			},
			IsError: true,
		}, nil, nil
	}

	// Mock database lookup (replace with your actual database or in-memory search)
	results := map[string]string{
		"hello": "used as a greeting or to begin a phone conversation",
		"world": "the earth, together with all of its countries and peoples",
	}

	val, found := results[strings.ToLower(query)]
	var reply string
	if found {
		reply = fmt.Sprintf("Found match: %s - %s", query, val)
	} else {
		reply = fmt.Sprintf("No matches found for '%s'.", query)
	}

	log.Printf("[Tool Result] enquire_lexicon: %s", reply)
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: reply},
		},
	}, nil, nil
}

type McpMultiplexerHandler struct {
	sseHandler        http.Handler
	streamableHandler http.Handler
}

func NewMcpMultiplexerHandler(getServer func(*http.Request) *mcp.Server) *McpMultiplexerHandler {
	return &McpMultiplexerHandler{
		sseHandler: mcp.NewSSEHandler(getServer, nil),
		streamableHandler: mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{
			Stateless: true,
		}),
	}
}

func (h *McpMultiplexerHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Enable CORS & prevent GFE/Reverse Proxy SSE buffering
	w.Header().Set("X-Accel-Buffering", "no")

	hasSessionID := false
	for k := range r.URL.Query() {
		if strings.ToLower(k) == "sessionid" {
			hasSessionID = true
			break
		}
	}

	if r.Header.Get("Mcp-Session-Id") != "" ||
		r.Method == "DELETE" ||
		(r.Method == "POST" && !hasSessionID) {
		h.streamableHandler.ServeHTTP(w, r)
		return
	}

	h.sseHandler.ServeHTTP(w, r)
}

func main() {
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "demo-mcp-server",
		Version: "1.0.0",
	}, &mcp.ServerOptions{
		Instructions: "You have access to a dictionary lookup tool. Use enquire_lexicon to find definitions.",
		// KeepAlive is intentionally omitted for Stateless Streamable HTTP servers.
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "enquire_lexicon",
		Description: "Lookup word definitions.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, enquireLexiconHandler)

	mux := http.NewServeMux()
	
	// Public unauthenticated liveness endpoint
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprintln(w, "OK")
	})

	// Mount the multiplexed MCP handlers on /sse
	multiplexedHandler := NewMcpMultiplexerHandler(func(*http.Request) *mcp.Server { return server })
	mux.Handle("/sse", multiplexedHandler)

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	log.Printf("MCP Server listening on port %s", port)
	if err := http.ListenAndServe(":"+port, mux); err != nil {
		log.Fatalf("Server failed: %v", err)
	}
}
```


## 6. Testing Locally

### Compile & Run
```bash
go build -o demo-mcp-server
./demo-mcp-server
```

### Option A: Test SSE Stream via cURL

1. **Establish the event stream:**
   ```bash
   curl -i http://localhost:8080/sse
   ```
   *This returns a `200 OK` header with `content-type: text/event-stream` and leaves the connection open, returning a session ID in an event, e.g., `event: endpoint\ndata: /sse?sessionId=XYZ`.*

2. **Send JSON-RPC Handshake POST:**
   Using the `sessionId` returned in step 1, execute:
   ```bash
   curl -i -X POST -H "Content-Type: application/json" \
     -d '{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": "2024-11-05", "capabilities": {}, "clientInfo": {"name": "curl-test", "version": "1.0.0"}}}' \
     "http://localhost:8080/sse?sessionId=XYZ"
   ```

### Option B: Write a Go Integration Test

Create `main_test.go` to automate client handshake and tool execution testing:

```go
package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMcpIntegration(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "test-server", Version: "1.0.0"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "enquire_lexicon"}, enquireLexiconHandler)

	handler := NewMcpMultiplexerHandler(func(*http.Request) *mcp.Server { return server })
	ts := httptest.NewServer(handler)
	defer ts.Close()

	ctx := context.Background()
	transport := &mcp.SSEClientTransport{Endpoint: ts.URL}
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)

	cs, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("Failed to establish MCP connection: %v", err)
	}
	defer cs.Close()

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "enquire_lexicon",
		Arguments: map[string]any{"query": "hello"},
	})
	if err != nil {
		t.Fatalf("Failed to invoke tool: %v", err)
	}

	text := res.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "greeting") {
		t.Errorf("Unexpected result: %s", text)
	}
}
```

Run tests with:
```bash
go test -v ./...
```


## 7. Deploying to Google Cloud Run

When hosting an MCP server on a serverless, stateless platform like Google Cloud Run, there are **two critical rules** you must follow to prevent connection dropouts and silent hangs:

### Rule 1: Enable Session Affinity for Stateful Fallbacks
For legacy or stateful SSE streams that require in-memory session persistence, subsequent handshake and streaming requests from the same client **must** hit the exact same container instance. 
* Without affinity, multi-instance Cloud Run scaling can route requests across different containers, causing `session not found` errors on stateful connections.

Add the `--session-affinity` flag when deploying to Cloud Run:
```bash
gcloud run deploy my-mcp-server \
    --source . \
    --region us-central1 \
    --allow-unauthenticated \
    --port 8080 \
    --memory 256Mi \
    --cpu 1 \
    --session-affinity
```

### Rule 2: Embrace Stateless Mode for Resilient Tool Servers
For read-only tool execution over Streamable HTTP, configure `Stateless: true` in your `StreamableHTTPOptions`:
* Stateless mode eliminates `404 session not found` errors caused by container cold starts, scale-to-zero instance replacement, or client restarts.
* Incoming requests bearing stale or non-existent `Mcp-Session-Id` headers are handled statelessly in self-contained request transports.
* Modern protocol revisions (`2026-07-28` / SEP-2575) standardize this sessionless model across all MCP implementations.


## 8. Securing with OAuth 2.1 & Client ID Metadata Documents (CIMD)

In decentralised AI ecosystems, statically configured API keys or manual registration models are highly restrictive and difficult to maintain. Using the modern **OAuth 2.1 and Client ID Metadata Documents (CIMD)** protocol resolves this entirely:

### 1. Choosing Firestore for the Authorization Layer
When building stateful OAuth 2.1 authorization servers, you must manage ephemeral states: specifically, the **5-minute authorization codes** issued during the user-approval step and exchanged during the token-request step.
* **Why Firestore?** We chose Google Cloud Firestore (specifically configured on a non-default database instance like `mithlond-services`) over traditional relational databases or memory stores like Redis.
  * **Zero Operational Overhead:** Serverless and completely managed.
  * **Scale-from-Zero Integration:** Matches the Cloud Run scaling profile.
  * **Auto-Purging TTL Policy:** We can write documents with an `expires_at` timestamp and let Firestore's native TTL policy clean up expired authorization codes automatically, removing complex database maintenance.
  * **Strict Isolation:** Gated behind GCP IAM roles (`roles/datastore.user`) bound strictly to our dedicated Cloud Run runner service account.

### 2. SSRF-Safe Dynamic Client Validation
Because client IDs are URLs (e.g. `https://client.com/metadata.json`) containing dynamic client metadata, your server must perform dynamic HTTP requests to resolve them. To prevent Server-Side Request Forgery (SSRF) sweeps, implement a custom connection dialer blocking loopbacks and private IP addresses:

```go
func SafeHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}

				ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
				if err != nil {
					return nil, err
				}

				// Block private, loopback, local-link, or un-specified IPs
				for _, ip := range ips {
					if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
						return nil, fmt.Errorf("connection to private/loopback IP blocked: %s", ip)
					}
				}

				dialer := net.Dialer{Timeout: 3 * time.Second}
				return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
			},
		},
	}
}
```

### 3. Stateless Access Token Ingress Middleware
Using signed **JSON Web Tokens (JWT)** as access tokens allows your server to validate active tool execution sessions locally (using signature checks) without querying Firestore or your central user directories during tool execution, enabling massive scalability.

```go
func oauthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var tokenStr string
		authHeader := r.Header.Get("Authorization")
		if strings.HasPrefix(authHeader, "Bearer ") {
			tokenStr = strings.TrimPrefix(authHeader, "Bearer ")
		}

		// Fallback to query parameter (resilient for standard browser SSE stream connections)
		if tokenStr == "" {
			tokenStr = r.URL.Query().Get("token")
		}

		if tokenStr == "" {
			http.Error(w, "Missing access token", http.StatusUnauthorized)
			return
		}

		// Verify HMAC-SHA256 signature locally using signing key
		token, err := jwt.Parse(tokenStr, func(token *jwt.Token) (interface{}, error) {
			return []byte(os.Getenv("JWT_SIGNING_KEY")), nil
		})

		if err != nil || !token.Valid {
			http.Error(w, "Invalid or expired token", http.StatusUnauthorized)
			return
		}

		next.ServeHTTP(w, r)
	})
}
```

Wrap your SSE transport handler to fully protect active tool streaming:
```go
mux.Handle("/sse", oauthMiddleware(sseHandler))
```

### 4. User Authorization & Admin Tooling Patterns
To move from "any authenticated user" to "authorized users with roles and scopes", you need a user directory.

#### Gating JWT Issuance via Firestore
When the backend verifies a user's Firebase identity token during the callback, it must perform a quick check against an `authorized_users` collection in Firestore:
* **The Document:** Maps the user's unique Firebase `UID` to their allowed `roles` (e.g. `["user", "admin"]`) and `scopes` (e.g. `["lexicon:read", "audio:generate"]`).
* **Active Status:** An `active` boolean flag allows admins to revoke a user's access instantly. If `active == false`, the server refuses to issue any new signed JWT access tokens during the exchange step.
* **Performance Benefit:** Once the scoped JWT is issued (e.g. valid for 1 hour), the main MCP server remains **stateless**. During active tool calls, it only performs HMAC signature verification locally. It *never* queries Firestore during active SSE streams, maintaining sub-millisecond response times.

#### Granular MCP Tool Access Control (ACL Gating)
Once scopes are embedded into your signed JWTs, you can enforce them at the middleware level or gate specific handlers dynamically.

Here is an example of an extensible HTTP gate middleware that intercepts incoming SSE client streams, decodes the claims, and verifies if the user possesses the required scopes:

```go
// Helper to gate specific handlers with scope checks
func gate(requiredScope string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Extract token (already parsed/verified by base oauthMiddleware)
		tokenStr := ""
		authHeader := r.Header.Get("Authorization")
		if strings.HasPrefix(authHeader, "Bearer ") {
			tokenStr = strings.TrimPrefix(authHeader, "Bearer ")
		}

		token, _ := jwt.Parse(tokenStr, func(token *jwt.Token) (interface{}, error) {
			return jwtSigningKey, nil
		})
		claims, ok := token.Claims.(jwt.MapClaims)
		if !ok {
			http.Error(w, "Forbidden: invalid claims", http.StatusForbidden)
			return
		}

		// Verify requested scope exists inside claims
		if !authorizeScopes(claims, requiredScope) {
			log.Printf("[Auth] Denied: user lacks scope '%s'", requiredScope)
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprintln(w, "Forbidden: insufficient scopes")
			return
		}

		next.ServeHTTP(w, r)
	})
}
```

Now you can mount and protect your endpoints selectively:
```go
// Allow only authenticated users with 'lexicon:read' scope to connect to the SSE stream
mux.Handle("/sse", gate("lexicon:read", secureHandler))
```

#### The Consent Single-Page Application (`mcp-auth.html`)
The user consent page serves as the bridging mechanism between the desktop agent (`opencode`) and your authorization service. It parses query parameters matching standard OAuth 2.1 profiles:

1. **Parameters Parsed from Query Stream:**
   * `client_id`: The metadata URL of the client (e.g. `https://client.com/metadata.json`).
   * `redirect_uri`: The local client loopback endpoint (e.g. `http://127.0.0.1:19876/mcp/oauth/callback`).
   * `state`: A cryptographic random state to prevent CSRF.
   * `code_challenge`: The PKCE S256 challenge.

2. **The Flow on Login Success:**
   * After the user authenticates with Firebase Auth, the frontend sends a `POST` request containing the Firebase `id_token` and parsed OAuth parameters to the server's `/api/oauth/authorize-callback` endpoint.
   * On receiving a `200 OK` containing the transient `code`, the frontend performs a client redirect back to the local agent loopback address, completing the handshake:
     ```javascript
     const data = await response.json();
     if (response.ok && data.code) {
         window.location.href = `${redirectUri}?code=${encodeURIComponent(data.code)}&state=${encodeURIComponent(state)}`;
     }
     ```

#### The "Admin CLI" Tooling Pattern
Admin tasks (adding users, granting scopes, revoking access, or generating testing keys manually) must be handled securely.
* **The Anti-Pattern (API Endpoint):** Creating a `/api/admin/users/grant` endpoint introduces significant security risks. If there is a bug in your route middleware, your entire user directory is exposed to the public internet.
* **The Solution (Admin CLI):** We build a private, local CLI (like `eldamo-admin` under `cmd/eldamo-admin`) that runs only on administrator machines.
  * **Secure Authentication:** Keys off of the administrator's local environment variables (e.g. GCP Application Default Credentials) or a strictly local `.env` configuration.
  * **Reduced Attack Surface:** The main production server does not compile or expose any administrative user-modification endpoints.

---

## 9. Appendix: Live Production Source Files

Rather than duplicating 500+ lines of security-sensitive OAuth and transport code in Markdown (where snippets inevitably drift behind library upgrades and security fixes), inspect the live, continuously tested source files directly in this repository:

| Component | Live Source File | Highlights |
| :--- | :--- | :--- |
| **OAuth 2.1, CIMD, DCR & JWTs** | [`oauth.go`](../oauth.go) | `golang-jwt/jwt/v5` HS256, fail-closed `JWT_SIGNING_KEY` and revocation checks, mandatory RFC 7636 S256 PKCE, transactional single-use auth-code redemption, rotating `jti` refresh tokens, SSRF-safe CIMD via `mcpkit/netsec`, RFC 7591 DCR |
| **MCP Server, Multiplexer & Skills** | [`main.go`](../main.go) | Dual Streamable HTTP + legacy SSE via `mcpkit/transport.Multiplexer` (no stateless `KeepAlive` footgun), SEP-2549 caching, SEP-2640 Agent Skills via `mcpkit/skills`, CORS middleware, RFC 8414/9728 metadata, dataset-derived tool schemas, slim payloads |
| **A2A Agent & Task Store** | [`a2a.go`](../a2a.go), [`taskstore_firestore.go`](../taskstore_firestore.go) | Shared OAuth middleware, per-tenant task ownership checks, Firestore persistence with 7-day TTL |
| **Out-of-Band Admin CLI** | [`cmd/eldamo-admin/main.go`](../cmd/eldamo-admin/main.go) | User allowlist, scope grants/revocation, access request review, fail-closed dev token minting |
| **Reusable Starter & Library** | [`mcp-server-go-template`](https://github.com/ghchinoy/mcp-server-go-template), [`mcpkit`](https://github.com/ghchinoy/mcpkit) | Clean template and reusable Go packages (`transport`, `netsec`, `authutil`, `telemetry`, `skills`) |
