package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/firestore"
	firebase "firebase.google.com/go/v4"
	"firebase.google.com/go/v4/auth"
	"github.com/golang-jwt/jwt/v5"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

var (
	firestoreClient *firestore.Client
	firebaseAuth    *auth.Client
)

// contextKey is an unexported type for context keys in this package, preventing
// collisions with keys from other packages.
type contextKey int

const (
	claimsKey  contextKey = iota // verified JWT MapClaims
	baseURLKey                   // scheme://host derived from the request
)

// ClaimsFromContext returns the verified JWT MapClaims stashed by oauthMiddleware.
// Returns false if no claims are present (should not happen in authenticated handlers).
func ClaimsFromContext(ctx context.Context) (jwt.MapClaims, bool) {
	claims, ok := ctx.Value(claimsKey).(jwt.MapClaims)
	return claims, ok
}

// BaseURLFromContext returns the scheme://host string stashed by oauthMiddleware.
// Used by the extended AgentCard producer to build absolute URLs without needing
// an *http.Request.
func BaseURLFromContext(ctx context.Context) string {
	s, _ := ctx.Value(baseURLKey).(string)
	return s
}

// scopesSlice extracts the "scopes" claim as a []string. jwt-go stores JSON
// arrays as []any after parsing, so we convert here.
func scopesSlice(claims jwt.MapClaims) []string {
	raw, _ := claims["scopes"].([]any)
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		if str, ok := s.(string); ok {
			out = append(out, str)
		}
	}
	return out
}

// bypassClaims are injected into the context when AUTH_BYPASS=true so that
// downstream handlers (gate, A2A interceptor) behave consistently.
var bypassClaims = jwt.MapClaims{
	"sub":  "bypass-user",
	"type": "access",
	"scopes": []any{
		"lexicon:read", "audio:generate",
		"agent:invoke", "skill:name-generate", "skill:translate", "skill:neologism",
	},
}

// initFirebase initializes the Firebase App, Auth Client, and Firestore Client
// targeting the specific 'mithlond-services' database.
func initFirebase() {
	ctx := context.Background()

	projectID := os.Getenv("FIREBASE_PROJECT_ID")
	if projectID == "" {
		projectID = "testingproject-19c4c"
	}

	databaseID := os.Getenv("FIREBASE_DATABASE")
	if databaseID == "" {
		databaseID = "mithlond-services"
	}

	// Initialize Firebase App
	config := &firebase.Config{
		ProjectID: projectID,
	}
	app, err := firebase.NewApp(ctx, config)
	if err != nil {
		log.Fatalf("Failed to initialize Firebase App: %v", err)
	}

	// Initialize Firebase Auth
	firebaseAuth, err = app.Auth(ctx)
	if err != nil {
		log.Fatalf("Failed to initialize Firebase Auth Client: %v", err)
	}

	// Initialize Cloud Firestore with explicit Database ID (mithlond-services)
	firestoreClient, err = firestore.NewClientWithDatabase(ctx, projectID, databaseID)
	if err != nil {
		log.Fatalf("Failed to initialize Firestore Client: %v", err)
	}

	log.Printf("Successfully initialized Firebase Auth and Firestore database %q on project %q.", databaseID, projectID)
}

var allowLocalIPs = false

// SafeHTTPClient returns an http.Client equipped with a custom dialer that blocks internal/private IP ranges (SSRF protection).
func SafeHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}

				// 1. Resolve host to IP addresses
				ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
				if err != nil {
					return nil, err
				}

				// 2. Block connection if any resolved IP belongs to a private, loopback, or local-link network
				if !allowLocalIPs {
					for _, ip := range ips {
						if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
							return nil, fmt.Errorf("connection to private/loopback IP blocked: %s", ip)
						}
					}
				}

				// 3. Establish TCP connection safely
				dialer := net.Dialer{
					Timeout: 3 * time.Second,
				}
				return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].String(), port))
			},
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			if req.URL.Scheme != "https" {
				return fmt.Errorf("redirect to non-HTTPS scheme blocked: %s", req.URL.Scheme)
			}
			return nil
		},
	}
}

type ClientIDMetadata struct {
	ClientID     string   `json:"client_id"`
	ClientName   string   `json:"client_name"`
	RedirectURIs []string `json:"redirect_uris"`
	JWKSUri      string   `json:"jwks_uri,omitempty"`
}

// FetchAndValidateCIMD fetches the client metadata document and validates it dynamically.
func FetchAndValidateCIMD(ctx context.Context, clientIDUrl string) (*ClientIDMetadata, error) {
	parsedURL, err := url.Parse(clientIDUrl)
	if err != nil {
		return nil, fmt.Errorf("invalid client ID URL format: %w", err)
	}

	// Force HTTPS to guarantee transport encryption and verify TLS certificates
	// Exception for localhost/loopback during local testing
	isLocal := parsedURL.Hostname() == "localhost" || parsedURL.Hostname() == "127.0.0.1"
	if parsedURL.Scheme != "https" && !isLocal {
		return nil, errors.New("client ID URL must use secure https scheme")
	}

	// Append a dynamic query parameter to completely bypass any GFE/outbound intermediate caches
	cacheSep := "?"
	if strings.Contains(clientIDUrl, "?") {
		cacheSep = "&"
	}
	cacheBusterURL := fmt.Sprintf("%s%s_cb=%d", clientIDUrl, cacheSep, time.Now().UnixNano())

	client := SafeHTTPClient()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cacheBusterURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Eldamo-MCP-Server-Auth/1.0")
	// Prevent any caching of metadata retrieval
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("Pragma", "no-cache")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch client metadata: %w", err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("received non-200 status from client domain: %d", resp.StatusCode)
	}

	var meta ClientIDMetadata
	if err := json.NewDecoder(resp.Body).Decode(&meta); err != nil {
		return nil, fmt.Errorf("failed to parse metadata JSON: %w", err)
	}

	// Validation 1: Self-Referential Match
	if meta.ClientID != clientIDUrl {
		return nil, fmt.Errorf("client_id in document (%s) does not match fetched URL (%s)", meta.ClientID, clientIDUrl)
	}

	// Validation 2: Ensure redirect URIs exist
	if len(meta.RedirectURIs) == 0 {
		return nil, errors.New("metadata contains empty redirect_uris array")
	}

	return &meta, nil
}

// --- RFC 7591 Dynamic Client Registration (DCR) ---
//
// DCR is a second, coexisting front door for client onboarding alongside CIMD
// (client-id-as-URL). Clients that speak DCR (e.g. Gemini Spark) POST their
// metadata to the registration endpoint and receive an opaque client_id. Both
// mechanisms converge on the SAME authorization_code + PKCE core and issue the
// same HMAC JWT — "shared core, thin adapters". This server is a public/PKCE
// authorization server, so registered clients are public (no client_secret;
// token_endpoint_auth_method "none").

const (
	// registeredClientsCollection is the Firestore collection (in the
	// mithlond-services database) where DCR clients are persisted.
	registeredClientsCollection = "registered_clients"
	// dynamicClientIDPrefix marks locally-issued client_ids so they are never
	// confused with CIMD client-id URLs (which are https URLs).
	dynamicClientIDPrefix = "mcp-client-"
	// maxRedirectURIs bounds abuse of the open registration endpoint.
	maxRedirectURIs = 10
)

// ClientRegistrationRequest is the subset of RFC 7591 client metadata accepted
// by the registration endpoint.
type ClientRegistrationRequest struct {
	RedirectURIs            []string `json:"redirect_uris"`
	ClientName              string   `json:"client_name,omitempty"`
	GrantTypes              []string `json:"grant_types,omitempty"`
	ResponseTypes           []string `json:"response_types,omitempty"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method,omitempty"`
	Scope                   string   `json:"scope,omitempty"`
}

// ClientRegistrationResponse is the RFC 7591 registration response for a public
// client. Note the deliberate absence of client_secret.
type ClientRegistrationResponse struct {
	ClientID                string   `json:"client_id"`
	ClientIDIssuedAt        int64    `json:"client_id_issued_at"`
	RedirectURIs            []string `json:"redirect_uris"`
	ClientName              string   `json:"client_name,omitempty"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	Scope                   string   `json:"scope,omitempty"`
}

// validateRedirectURIForRegistration enforces https, or http on a loopback host
// (RFC 8252), for a dynamically-registered redirect URI.
func validateRedirectURIForRegistration(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid redirect_uri %q: %w", raw, err)
	}
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1") {
		return nil
	}
	return fmt.Errorf("redirect_uri %q must be https or http on a loopback host", raw)
}

// buildClientRegistration validates an RFC 7591 request and produces the public
// client registration response (no client_secret; token_endpoint_auth_method
// "none"). It is deterministic except for the generated client_id and timestamp,
// so it is unit-testable without Firestore.
func buildClientRegistration(req *ClientRegistrationRequest) (*ClientRegistrationResponse, error) {
	if len(req.RedirectURIs) == 0 {
		return nil, errors.New("redirect_uris is required and must be non-empty")
	}
	if len(req.RedirectURIs) > maxRedirectURIs {
		return nil, fmt.Errorf("too many redirect_uris (max %d)", maxRedirectURIs)
	}
	for _, uri := range req.RedirectURIs {
		if err := validateRedirectURIForRegistration(uri); err != nil {
			return nil, err
		}
	}

	// Public (PKCE) authorization server: only "none" is supported.
	authMethod := req.TokenEndpointAuthMethod
	if authMethod == "" {
		authMethod = "none"
	}
	if authMethod != "none" {
		return nil, fmt.Errorf("unsupported token_endpoint_auth_method %q (only 'none' is supported)", authMethod)
	}

	grantTypes := req.GrantTypes
	if len(grantTypes) == 0 {
		grantTypes = []string{"authorization_code", "refresh_token"}
	}
	responseTypes := req.ResponseTypes
	if len(responseTypes) == 0 {
		responseTypes = []string{"code"}
	}

	return &ClientRegistrationResponse{
		ClientID:                dynamicClientIDPrefix + generateRandomString(32),
		ClientIDIssuedAt:        time.Now().Unix(),
		RedirectURIs:            req.RedirectURIs,
		ClientName:              req.ClientName,
		GrantTypes:              grantTypes,
		ResponseTypes:           responseTypes,
		TokenEndpointAuthMethod: "none",
		Scope:                   req.Scope,
	}, nil
}

// handleClientRegistration implements RFC 7591 Dynamic Client Registration for
// public/PKCE clients (e.g. Gemini Spark). It issues an opaque client_id with no
// secret and persists the client's redirect_uris so the authorize flow can
const (
	dcrRateLimitWindow = time.Hour
	dcrRateLimitMax    = 10
	dcrClientTTL       = 90 * 24 * time.Hour
)

// ipRateLimiter tracks a bounded per-IP sliding window for unauthenticated
// endpoints like RFC 7591 Dynamic Client Registration.
type ipRateLimiter struct {
	mu     sync.Mutex
	hits   map[string][]time.Time
	window time.Duration
	limit  int
}

func newIPRateLimiter(window time.Duration, limit int) *ipRateLimiter {
	return &ipRateLimiter{
		hits:   make(map[string][]time.Time),
		window: window,
		limit:  limit,
	}
}

func (l *ipRateLimiter) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	cutoff := now.Add(-l.window)

	// Periodically sweep expired keys to keep map size bounded.
	if len(l.hits) > 1000 {
		for k, timestamps := range l.hits {
			if len(timestamps) == 0 || !timestamps[len(timestamps)-1].After(cutoff) {
				delete(l.hits, k)
			}
		}
	}

	recent := l.hits[ip][:0]
	for _, ts := range l.hits[ip] {
		if ts.After(cutoff) {
			recent = append(recent, ts)
		}
	}
	if len(recent) >= l.limit {
		l.hits[ip] = recent
		return false
	}
	l.hits[ip] = append(recent, now)
	return true
}

func (l *ipRateLimiter) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hits = make(map[string][]time.Time)
}

var (
	dcrRateLimiter = newIPRateLimiter(dcrRateLimitWindow, dcrRateLimitMax)
	lookupUser     = getUser
)

func clientIPFromRequest(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		first, _, _ := strings.Cut(xff, ",")
		if ip := strings.TrimSpace(first); ip != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

// validate them — the DCR analogue of fetching a CIMD document. Registration is
// open (unauthenticated) per RFC 7591; abuse is bounded by per-IP rate limiting,
// strict redirect_uri validation, a 90-day TTL, and the public-client-only policy.
func handleClientRegistration(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Content-Type", "application/json")

	clientIP := clientIPFromRequest(r)
	if !dcrRateLimiter.allow(clientIP, time.Now()) {
		log.Printf("[DCR] Rate limit exceeded for IP %q", clientIP)
		w.Header().Set("Retry-After", fmt.Sprintf("%d", int(dcrRateLimitWindow.Seconds())))
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":             "too_many_requests",
			"error_description": "Client registration rate limit exceeded; try again later",
		})
		return
	}

	var req ClientRegistrationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		log.Printf("[DCR] Failed to decode registration request: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":             "invalid_client_metadata",
			"error_description": "Request body must be valid JSON client metadata",
		})
		return
	}

	reg, err := buildClientRegistration(&req)
	if err != nil {
		log.Printf("[DCR] Rejected registration: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":             "invalid_redirect_uri",
			"error_description": err.Error(),
		})
		return
	}

	// Persist so the authorize flow can later validate redirect_uris.
	// expires_at enables Firestore TTL cleanup of stale/scanner registrations.
	if firestoreClient != nil {
		now := time.Now()
		_, err = firestoreClient.Collection(registeredClientsCollection).Doc(reg.ClientID).Set(r.Context(), map[string]any{
			"client_id":                  reg.ClientID,
			"client_name":                reg.ClientName,
			"redirect_uris":              reg.RedirectURIs,
			"grant_types":                reg.GrantTypes,
			"response_types":             reg.ResponseTypes,
			"token_endpoint_auth_method": reg.TokenEndpointAuthMethod,
			"scope":                      reg.Scope,
			"created_at":                 now,
			"expires_at":                 now.Add(dcrClientTTL),
		})
		if err != nil {
			log.Printf("[DCR] Firestore write failed: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error":             "server_error",
				"error_description": "Failed to persist client registration",
			})
			return
		}
	}

	log.Printf("[DCR] Registered public client %q (name=%q, %d redirect_uris)", reg.ClientID, reg.ClientName, len(reg.RedirectURIs))
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(reg)
}

// isURLClientID reports whether a client_id is a CIMD client-id URL (vs. an
// opaque DCR-issued identifier).
func isURLClientID(clientID string) bool {
	return strings.HasPrefix(clientID, "https://") || strings.HasPrefix(clientID, "http://")
}

// resolveClient resolves a client_id to its metadata via the appropriate
// onboarding mechanism: CIMD (client-id-as-URL) for URL client_ids, or the
// locally-registered DCR store for opaque client_ids. Both converge on the same
// downstream authorization_code + PKCE flow.
func resolveClient(ctx context.Context, clientID string) (*ClientIDMetadata, error) {
	if isURLClientID(clientID) {
		return FetchAndValidateCIMD(ctx, clientID)
	}
	return getRegisteredClient(ctx, clientID)
}

// getRegisteredClient loads a DCR-registered client from Firestore and adapts it
// to the shared ClientIDMetadata shape used by the authorize flow.
func getRegisteredClient(ctx context.Context, clientID string) (*ClientIDMetadata, error) {
	if firestoreClient == nil {
		return nil, errors.New("client registration store unavailable")
	}
	doc, err := firestoreClient.Collection(registeredClientsCollection).Doc(clientID).Get(ctx)
	if err != nil {
		return nil, fmt.Errorf("unknown client_id %q: %w", clientID, err)
	}
	data := doc.Data()
	meta := &ClientIDMetadata{ClientID: clientID}
	meta.ClientName, _ = data["client_name"].(string)
	if raw, ok := data["redirect_uris"].([]any); ok {
		for _, u := range raw {
			if s, ok := u.(string); ok {
				meta.RedirectURIs = append(meta.RedirectURIs, s)
			}
		}
	}
	if len(meta.RedirectURIs) == 0 {
		return nil, errors.New("registered client has no redirect_uris")
	}
	return meta, nil
}

type AuthCallbackPayload struct {
	IDToken       string `json:"id_token"`
	ClientID      string `json:"client_id"`
	RedirectURI   string `json:"redirect_uri"`
	CodeChallenge string `json:"code_challenge,omitempty"`
}

// compareRedirectURIs checks if the requested URI matches an allowed URI.
// For localhost/loopback redirect URIs, it compares them ignoring the port number (RFC 8252 compliant).
func compareRedirectURIs(requested, allowed string) bool {
	if requested == allowed {
		return true
	}

	reqURL, err := url.Parse(requested)
	if err != nil {
		return false
	}
	allURL, err := url.Parse(allowed)
	if err != nil {
		return false
	}

	// If both are loopback, we compare scheme, path, and host, but ignore port
	isReqLoopback := reqURL.Hostname() == "localhost" || reqURL.Hostname() == "127.0.0.1"
	isAllLoopback := allURL.Hostname() == "localhost" || allURL.Hostname() == "127.0.0.1"

	if isReqLoopback && isAllLoopback {
		return reqURL.Scheme == allURL.Scheme &&
			reqURL.Path == allURL.Path &&
			(reqURL.Hostname() == allURL.Hostname() ||
				(reqURL.Hostname() == "localhost" && allURL.Hostname() == "127.0.0.1") ||
				(reqURL.Hostname() == "127.0.0.1" && allURL.Hostname() == "localhost"))
	}

	return false
}

// handleAuthCallback handles secure user authentication callback from the frontend SPA.
func handleAuthCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var payload AuthCallbackPayload
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		log.Printf("[OAuth] Failed to decode payload: %v", err)
		http.Error(w, "Invalid request payload", http.StatusBadRequest)
		return
	}

	// 1. Verify User ID Token came from our authorized Firebase Frontend SPA
	decodedToken, err := firebaseAuth.VerifyIDToken(r.Context(), payload.IDToken)
	if err != nil {
		log.Printf("[OAuth] ID Token verification failed: %v", err)
		http.Error(w, "Unauthorized user session", http.StatusUnauthorized)
		return
	}

	// 1.5. Check if user is authorized in Firestore
	user, err := getUser(r.Context(), decodedToken.UID)

	// Pre-registration logic: If user not found, check if email is pre-registered
	if err != nil {
		// Attempt to find by email with an empty UID (unactivated pre-registration)
		query := firestoreClient.Collection("authorized_users").Where("email", "==", decodedToken.Claims["email"]).Where("uid", "==", "").Documents(r.Context())
		doc, qErr := query.Next()
		if qErr == nil {
			// Found a pre-registered email — activate by linking their Firebase UID.
			if _, uErr := doc.Ref.Update(r.Context(), []firestore.Update{
				{Path: "uid", Value: decodedToken.UID},
				{Path: "active", Value: true},
			}); uErr == nil {
				// Read the user directly from the existing (email-keyed) document
				// snapshot rather than calling getUser(uid), which would look up a
				// UID-keyed document that was never created.
				var activated User
				if dErr := doc.DataTo(&activated); dErr == nil {
					activated.UID = decodedToken.UID
					activated.Active = true
					user, err = &activated, nil
					log.Printf("[OAuth] Pre-registered user %q (%s) activated on first login", decodedToken.UID, activated.Email)
				}
			} else {
				log.Printf("[OAuth] Failed to activate pre-registered user %q: %v", decodedToken.Claims["email"], uErr)
			}
		}
	}

	if err != nil || !user.Active {
		log.Printf("[OAuth] User %q not authorized or inactive", decodedToken.UID)
		http.Error(w, "User not authorized", http.StatusForbidden)
		return
	}

	userEmail, _ := decodedToken.Claims["email"].(string)
	log.Printf("[OAuth] Authenticated session for user %q (%s)", decodedToken.UID, userEmail)

	// 2. Validate Client Identity and Metadata. resolveClient dispatches on the
	// client_id shape: CIMD (client-id-as-URL) or a DCR-registered client_id.
	clientMeta, err := resolveClient(r.Context(), payload.ClientID)
	if err != nil {
		log.Printf("[OAuth] Client validation failed for %s: %v", payload.ClientID, err)
		http.Error(w, fmt.Sprintf("Client validation failed: %s", err.Error()), http.StatusForbidden)
		return
	}

	// 3. Confirm requested Redirect URI is explicitly authorized in CIMD
	isRedirectAllowed := false
	for _, uri := range clientMeta.RedirectURIs {
		if compareRedirectURIs(payload.RedirectURI, uri) {
			isRedirectAllowed = true
			break
		}
	}
	if !isRedirectAllowed {
		log.Printf("[OAuth] Redirect URI %q not authorized for client %q", payload.RedirectURI, payload.ClientID)
		http.Error(w, "Unauthorized redirect URI", http.StatusForbidden)
		return
	}

	// 4. Generate a secure, transient random Authorization Code (32 chars)
	authCode := generateRandomString(32)

	// 5. Store temporary code mapping to Firestore (expires in 5 minutes)
	expiresAt := time.Now().Add(5 * time.Minute)
	_, err = firestoreClient.Collection("mcp_auth_codes").Doc(authCode).Set(r.Context(), map[string]any{
		"client_id":      payload.ClientID,
		"user_uid":       decodedToken.UID,
		"redirect_uri":   payload.RedirectURI,
		"code_challenge": payload.CodeChallenge,
		"expires_at":     expiresAt,
	})
	if err != nil {
		log.Printf("[OAuth] Database write failed: %v", err)
		http.Error(w, "Internal database error", http.StatusInternalServerError)
		return
	}

	// 6. Return code to the frontend SPA so it can redirect the user
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": authCode})
}

// generateRandomString generates a cryptographically secure random string of length n.
func generateRandomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)[:n]
}

// authorizeScopes is a simple helper to check if a required scope is present in the token's claims.
func authorizeScopes(claims jwt.MapClaims, requiredScope string) bool {
	scopes, ok := claims["scopes"].([]any)
	if !ok {
		return false
	}
	for _, s := range scopes {
		if s == requiredScope {
			return true
		}
	}
	return false
}

// getUser retrieves a user document from 'authorized_users'.
func getUser(ctx context.Context, uid string) (*User, error) {
	doc, err := firestoreClient.Collection("authorized_users").Doc(uid).Get(ctx)
	if err != nil {
		return nil, err
	}

	var user User
	if err := doc.DataTo(&user); err != nil {
		return nil, err
	}
	return &user, nil
}

var (
	jwtSigningKey = []byte(getJWTSigningKey())
	jwtParser     = jwt.NewParser(
		jwt.WithValidMethods([]string{"HS256"}),
		jwt.WithLeeway(30*time.Second),
	)
)

func getJWTSigningKey() string {
	key := os.Getenv("JWT_SIGNING_KEY")
	if key == "" {
		if os.Getenv("K_SERVICE") != "" {
			log.Fatal("[Auth] FATAL: Running in production (K_SERVICE is set) without JWT_SIGNING_KEY environment variable!")
		}
		log.Printf("[Auth] WARNING: JWT_SIGNING_KEY not set. Using insecure fallback dev signing key.")
		key = "temporary-dev-signing-key-mithlond"
	}
	return key
}

// userCacheEntry caches user active state and token_version for up to userCacheTTL.
type userCacheEntry struct {
	active       bool
	tokenVersion int
	expiresAt    time.Time
}

var (
	userCacheMu  sync.RWMutex
	userCache    = make(map[string]userCacheEntry)
	userCacheTTL = 60 * time.Second
)

// extractTokenVersion parses the 'tv' claim from MapClaims.
// Missing or non-integer tv claim is treated as version 0 for backward compatibility.
func extractTokenVersion(claims jwt.MapClaims) int {
	val, ok := claims["tv"]
	if !ok {
		return 0
	}
	switch v := val.(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	default:
		return 0
	}
}

// validateUserRevocation checks if a user is active and whether their token version
// has been revoked (e.g. tokenVersion in JWT < tokenVersion in Firestore).
// It caches the user state in-memory for up to userCacheTTL (60s) to keep active
// MCP tool execution fast and stateless, while bounding the revocation window to <=60s.
func validateUserRevocation(ctx context.Context, uid string, tokenVersion int) (bool, string) {
	if uid == "" {
		return false, "Missing user identifier in token claims"
	}

	userCacheMu.RLock()
	entry, found := userCache[uid]
	userCacheMu.RUnlock()

	now := time.Now()
	if !found || now.After(entry.expiresAt) {
		// In unit tests or standalone dev mode without Firestore initialized, allow valid tokens
		if firestoreClient == nil {
			return true, ""
		}

		// Cache miss or expired — fetch latest from Firestore
		user, err := getUser(ctx, uid)
		if err != nil {
			// Log transient Firestore lookup error and allow cryptographically valid token to proceed
			log.Printf("[Auth] Warning: Firestore lookup for user %s failed during revocation check: %v", uid, err)
			return true, ""
		}

		entry = userCacheEntry{
			active:       user.Active,
			tokenVersion: user.TokenVersion,
			expiresAt:    now.Add(userCacheTTL),
		}

		userCacheMu.Lock()
		userCache[uid] = entry
		userCacheMu.Unlock()
	}

	if !entry.active {
		return false, "User account is inactive or revoked"
	}
	if tokenVersion < entry.tokenVersion {
		return false, "Token has been revoked by a security update"
	}

	return true, ""
}

// generateJWT generates a signed stateless JWT for the given user, client, type, and expiration.
func generateJWT(user *User, clientID, issuer string, duration time.Duration, tokenType string) (string, error) {
	claims := jwt.MapClaims{
		"sub":       user.UID,
		"client_id": clientID,
		"scopes":    user.Scopes,
		"roles":     user.Roles,
		"tv":        user.TokenVersion,
		"iss":       issuer,
		"type":      tokenType,
		"iat":       time.Now().Unix(),
		"exp":       time.Now().Add(duration).Unix(),
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(jwtSigningKey)
}

// TokenResponse represents the standard OAuth 2.0 token response payload.
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token,omitempty"`
	Scope        string `json:"scope,omitempty"`
}

// handleTokenExchange exchanges a temporary authorization code or a refresh token for access tokens.
func handleTokenExchange(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Parse parameters (supporting both application/x-www-form-urlencoded and application/json)
	var grantType, code, redirectURI, clientID, codeVerifier, refreshTokenParam string

	contentType := r.Header.Get("Content-Type")
	if strings.HasPrefix(contentType, "application/json") {
		var payload map[string]string
		if err := json.NewDecoder(r.Body).Decode(&payload); err == nil {
			grantType = payload["grant_type"]
			code = payload["code"]
			redirectURI = payload["redirect_uri"]
			clientID = payload["client_id"]
			codeVerifier = payload["code_verifier"]
			refreshTokenParam = payload["refresh_token"]
		}
	} else {
		// Fallback to form values
		if err := r.ParseForm(); err == nil {
			grantType = r.FormValue("grant_type")
			code = r.FormValue("code")
			redirectURI = r.FormValue("redirect_uri")
			clientID = r.FormValue("client_id")
			codeVerifier = r.FormValue("code_verifier")
			refreshTokenParam = r.FormValue("refresh_token")
		}
	}

	// Dynamic base URL / issuer
	scheme := "https"
	if r.TLS == nil && (strings.HasPrefix(r.Host, "localhost:") || strings.HasPrefix(r.Host, "127.0.0.1:")) {
		scheme = "http"
	}
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	issuer := fmt.Sprintf("%s://%s", scheme, host)

	w.Header().Set("Content-Type", "application/json")

	// Standard error helper
	oauthError := func(status int, errCode, desc string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"error":             errCode,
			"error_description": desc,
		})
	}

	switch grantType {
	case "authorization_code":
		// codeTail is a short, non-sensitive suffix used to correlate log lines for a
		// single code across requests without printing the whole (one-time-use) code.
		codeTail := code
		if len(codeTail) > 8 {
			codeTail = codeTail[len(codeTail)-8:]
		}

		if code == "" || clientID == "" {
			log.Printf("[OAuth][token] invalid_request: missing required params (code_empty=%v client_id_empty=%v) client_id=%q", code == "", clientID == "", clientID)
			oauthError(http.StatusBadRequest, "invalid_request", "Missing required parameters (code, client_id)")
			return
		}

		// 1. Fetch authorization code from Firestore
		docRef := firestoreClient.Collection("mcp_auth_codes").Doc(code)
		docSnap, err := docRef.Get(r.Context())
		if err != nil {
			log.Printf("[OAuth][token] invalid_grant: authorization code not found (already used, wrong, or expired-and-TTL'd) code=...%s client_id=%q: %v", codeTail, clientID, err)
			oauthError(http.StatusBadRequest, "invalid_grant", "Invalid or expired authorization code")
			return
		}

		// Immediate deletion of the authorization code to enforce single-use (RFC 6749 / 2.1 compliance)
		_, _ = docRef.Delete(r.Context())

		data := docSnap.Data()

		// 2. Verify expiration
		expiresAt, ok := data["expires_at"].(time.Time)
		if !ok || time.Now().After(expiresAt) {
			log.Printf("[OAuth][token] invalid_grant: authorization code expired code=...%s client_id=%q expiresAt=%v now=%v", codeTail, clientID, expiresAt, time.Now())
			oauthError(http.StatusBadRequest, "invalid_grant", "Authorization code has expired")
			return
		}

		// 3. Verify client_id and redirect_uri parameters match
		storedClientID, _ := data["client_id"].(string)
		if storedClientID != clientID {
			log.Printf("[OAuth][token] invalid_grant: client_id mismatch code=...%s stored=%q request=%q", codeTail, storedClientID, clientID)
			oauthError(http.StatusBadRequest, "invalid_grant", "Client ID mismatch")
			return
		}

		storedRedirectURI, _ := data["redirect_uri"].(string)
		if storedRedirectURI != "" && storedRedirectURI != redirectURI {
			log.Printf("[OAuth][token] invalid_grant: redirect_uri mismatch code=...%s client_id=%q stored=%q request=%q", codeTail, clientID, storedRedirectURI, redirectURI)
			oauthError(http.StatusBadRequest, "invalid_grant", "Redirect URI mismatch")
			return
		}

		// 4. Verify PKCE S256 Challenge
		storedChallenge, _ := data["code_challenge"].(string)
		if storedChallenge != "" {
			if codeVerifier == "" {
				log.Printf("[OAuth][token] invalid_request: missing PKCE code_verifier code=...%s client_id=%q (code_challenge was set at authorize time)", codeTail, clientID)
				oauthError(http.StatusBadRequest, "invalid_request", "Missing PKCE code_verifier")
				return
			}
			// Compute SHA256 of verifier
			hash := sha256.Sum256([]byte(codeVerifier))
			computedChallenge := base64.RawURLEncoding.EncodeToString(hash[:])
			if computedChallenge != storedChallenge {
				log.Printf("[OAuth][token] invalid_grant: PKCE verifier mismatch code=...%s client_id=%q stored_challenge=%q computed_challenge=%q verifier_len=%d", codeTail, clientID, storedChallenge, computedChallenge, len(codeVerifier))
				oauthError(http.StatusBadRequest, "invalid_grant", "Invalid PKCE code_verifier")
				return
			}
		}

		userUID, _ := data["user_uid"].(string)

		// Re-fetch user to get latest scopes/roles
		user, err := getUser(r.Context(), userUID)
		if err != nil || !user.Active {
			log.Printf("[OAuth][token] invalid_grant: user not authorized or inactive code=...%s user_uid=%q err=%v", codeTail, userUID, err)
			oauthError(http.StatusForbidden, "invalid_grant", "User not authorized or inactive")
			return
		}

		log.Printf("[OAuth][token] authorization_code exchange succeeded code=...%s client_id=%q user_uid=%q", codeTail, clientID, userUID)

		// 5. Generate Access Token & Refresh Token (JWTs)
		accessToken, err := generateJWT(user, clientID, issuer, 1*time.Hour, "access")
		if err != nil {
			log.Printf("[OAuth] Access Token generation failed: %v", err)
			oauthError(http.StatusInternalServerError, "server_error", "Failed to generate access token")
			return
		}

		refreshToken, err := generateJWT(user, clientID, issuer, 30*24*time.Hour, "refresh")
		if err != nil {
			log.Printf("[OAuth] Refresh Token generation failed: %v", err)
			oauthError(http.StatusInternalServerError, "server_error", "Failed to generate refresh token")
			return
		}

		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(TokenResponse{
			AccessToken:  accessToken,
			TokenType:    "Bearer",
			ExpiresIn:    3600,
			RefreshToken: refreshToken,
			Scope:        strings.Join(user.Scopes, " "),
		})
		return

	case "refresh_token":
		if refreshTokenParam == "" {
			oauthError(http.StatusBadRequest, "invalid_request", "Missing refresh_token parameter")
			return
		}

		// Verify signed Refresh Token JWT
		token, err := jwtParser.Parse(refreshTokenParam, func(token *jwt.Token) (any, error) {
			if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
				return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
			}
			return jwtSigningKey, nil
		})

		if err != nil || !token.Valid {
			oauthError(http.StatusBadRequest, "invalid_grant", "Invalid or expired refresh token")
			return
		}

		claims, ok := token.Claims.(jwt.MapClaims)
		if !ok || claims["type"] != "refresh" {
			oauthError(http.StatusBadRequest, "invalid_grant", "Invalid refresh token type")
			return
		}

		userUID, _ := claims["sub"].(string)
		clientID, _ := claims["client_id"].(string)

		// Re-fetch user to get latest scopes/roles and current token_version
		user, err := lookupUser(r.Context(), userUID)
		if err != nil || !user.Active {
			oauthError(http.StatusForbidden, "invalid_grant", "User no longer authorized")
			return
		}

		// Reject refresh tokens issued before a revocation bump so `eldamo-admin revoke`
		// prevents silently minting a fresh access token from an older refresh token.
		tokenVersion := extractTokenVersion(claims)
		if tokenVersion < user.TokenVersion {
			log.Printf("[OAuth][token] invalid_grant: refresh token revoked for user_uid=%q (token_tv=%d < user_tv=%d)", userUID, tokenVersion, user.TokenVersion)
			oauthError(http.StatusBadRequest, "invalid_grant", "Refresh token has been revoked")
			return
		}

		// Generate fresh Access Token and Refresh Token (rotating the refresh token is standard/safe)
		accessToken, err := generateJWT(user, clientID, issuer, 1*time.Hour, "access")
		if err != nil {
			oauthError(http.StatusInternalServerError, "server_error", "Failed to generate access token")
			return
		}

		newRefreshToken, err := generateJWT(user, clientID, issuer, 30*24*time.Hour, "refresh")
		if err != nil {
			oauthError(http.StatusInternalServerError, "server_error", "Failed to generate refresh token")
			return
		}

		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(TokenResponse{
			AccessToken:  accessToken,
			TokenType:    "Bearer",
			ExpiresIn:    3600,
			RefreshToken: newRefreshToken,
			Scope:        strings.Join(user.Scopes, " "),
		})
		return

	default:
		log.Printf("[OAuth][token] unsupported_grant_type: %q client_id=%q content_type=%q", grantType, clientID, contentType)
		oauthError(http.StatusBadRequest, "unsupported_grant_type", "Supported grant types are 'authorization_code' and 'refresh_token'")
	}
}

// oauthMiddleware is an HTTP middleware that intercepts requests, extracts the
// signed stateless JWT access token, and verifies its signature and validity.
// If AUTH_BYPASS is set to "true", authentication is disabled for local testing.
func oauthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if os.Getenv("AUTH_BYPASS") == "true" {
			log.Printf("[Auth] AUTH_BYPASS enabled, skipping authentication for %s %s", r.Method, r.URL.Path)
			ctx := context.WithValue(r.Context(), claimsKey, bypassClaims)
			ctx = context.WithValue(ctx, baseURLKey, requestBaseURL(r))
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		// 1. Try to extract bearer token from Authorization header
		var tokenStr string
		authHeader := r.Header.Get("Authorization")
		if authHeader != "" {
			if strings.HasPrefix(authHeader, "Bearer ") {
				tokenStr = strings.TrimPrefix(authHeader, "Bearer ")
			}
		}

		// 2. Fallback to extracting token from URL query parameters (resilient for standard SSE connections)
		if tokenStr == "" {
			tokenStr = r.URL.Query().Get("token")
			if tokenStr == "" {
				tokenStr = r.URL.Query().Get("access_token")
			}
		}

		if tokenStr == "" {
			// No token at all — expected for health-check probes (e.g. Spark's
			// bare HEAD /sse before each conversation turn). Log concisely; do
			// NOT dump headers here as that produces noisy output on every probe.
			log.Printf("[Auth] Rejected request %s %s: Missing access token", r.Method, r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			// Add standard WWW-Authenticate header to signal OAuth 2.1 authentication
			// requirement. The resource_metadata parameter (RFC 9728) points clients
			// to the Protected Resource Metadata document so they can discover the
			// authorization server without dead-ending at a 404.
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(
				`Bearer realm="Mithlond", error="unauthorized", error_description="Missing access token", resource_metadata="%s/.well-known/oauth-protected-resource"`,
				requestBaseURL(r),
			))
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error":             "unauthorized",
				"error_description": "Missing access token in Authorization header or query parameter",
			})
			return
		}

		// 3. Verify and parse signed Access Token JWT
		token, err := jwtParser.Parse(tokenStr, func(token *jwt.Token) (any, error) {
			if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
				return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
			}
			return jwtSigningKey, nil
		})

		if err != nil || !token.Valid {
			// A token was present but failed validation — this is worth
			// inspecting. Log full headers to help diagnose key mismatches,
			// clock skew, or unexpected signing methods.
			log.Printf("[Auth] Rejected request %s %s: Invalid or expired token: %v", r.Method, r.URL.Path, err)
			log.Printf("[Auth] Debug Headers for %s %s: %+v", r.Method, r.URL.Path, r.Header)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(
				`Bearer realm="Mithlond", error="invalid_token", error_description="The provided access token is invalid or expired", resource_metadata="%s/.well-known/oauth-protected-resource"`,
				requestBaseURL(r),
			))
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error":             "invalid_token",
				"error_description": "The provided access token is invalid or expired",
			})
			return
		}

		claims, ok := token.Claims.(jwt.MapClaims)
		if !ok || claims["type"] != "access" {
			log.Printf("[Auth] Rejected request %s %s: Token claims are invalid", r.Method, r.URL.Path)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(
				`Bearer realm="Mithlond", error="invalid_token", error_description="Invalid token type or claims", resource_metadata="%s/.well-known/oauth-protected-resource"`,
				requestBaseURL(r),
			))
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error":             "invalid_token",
				"error_description": "Invalid token type or claims",
			})
			return
		}

		sub, _ := claims["sub"].(string)
		tokenVersion := extractTokenVersion(claims)

		valid, reason := validateUserRevocation(r.Context(), sub, tokenVersion)
		if !valid {
			log.Printf("[Auth] Rejected request %s %s for sub=%s: %s", r.Method, r.URL.Path, sub, reason)
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(
				`Bearer realm="Mithlond", error="invalid_token", error_description="%s", resource_metadata="%s/.well-known/oauth-protected-resource"`,
				reason,
				requestBaseURL(r),
			))
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error":             "invalid_token",
				"error_description": reason,
			})
			return
		}

		// Enforce RFC 8707 Resource Indicators when an audience claim is present.
		// Existing tokens without an aud claim remain accepted for backward compatibility.
		if audClaims, err := claims.GetAudience(); err == nil && len(audClaims) > 0 {
			baseURL := requestBaseURL(r)
			allowedResources := []string{
				baseURL + "/mcp",
				baseURL + "/sse",
				baseURL + a2aBasePath,
				baseURL,
			}
			matched := false
			for _, res := range allowedResources {
				if oauthex.MatchesResource(audClaims, res) {
					matched = true
					break
				}
			}
			if !matched {
				log.Printf("[Auth] Rejected request %s %s for sub=%s: token audience %v does not match %q", r.Method, r.URL.Path, sub, audClaims, baseURL)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(
					`Bearer realm="Mithlond", error="invalid_token", error_description="Token audience does not match this resource", resource_metadata="%s/.well-known/oauth-protected-resource"`,
					baseURL,
				))
				w.WriteHeader(http.StatusUnauthorized)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error":             "invalid_token",
					"error_description": "Token audience does not match this resource",
				})
				return
			}
		}

		// Signature and expiration are valid. Stash claims and baseURL so
		// downstream handlers (gate, A2A CallInterceptor, extended card
		// producer) can read them without access to *http.Request.
		ctx := context.WithValue(r.Context(), claimsKey, claims)
		ctx = context.WithValue(ctx, baseURLKey, requestBaseURL(r))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
