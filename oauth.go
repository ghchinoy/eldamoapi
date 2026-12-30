package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/firestore"
	firebase "firebase.google.com/go/v4"
	"firebase.google.com/go/v4/auth"
	"github.com/ghchinoy/mcpkit/authutil"
	"github.com/ghchinoy/mcpkit/netsec"
	"github.com/ghchinoy/mcpkit/telemetry"
	"github.com/golang-jwt/jwt/v5"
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

var (
	cimdHTTPClient   = netsec.SafeHTTPClient()
	trustedProxyHops int
)

// SafeHTTPClient returns an http.Client equipped with mcpkit/netsec's SSRF-safe
// dialer that blocks private, loopback, link-local, multicast, and unspecified IPs.
func SafeHTTPClient() *http.Client {
	return netsec.SafeHTTPClient()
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

	client := cimdHTTPClient
	if client == nil {
		client = netsec.SafeHTTPClient()
	}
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
	if err := json.NewDecoder(io.LimitReader(resp.Body, authutil.MaxCIMDResponseBytes)).Decode(&meta); err != nil {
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

// validateRedirectURIForRegistration enforces https, loopback http, or safe
// RFC 8252 custom schemes via mcpkit/authutil for dynamically-registered URIs.
func validateRedirectURIForRegistration(raw string) error {
	if !authutil.IsValidRedirectURIFormat(raw) {
		return fmt.Errorf("redirect_uri %q must be https, loopback http, or a valid RFC 8252 custom scheme", raw)
	}
	return nil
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

const (
	dcrClientTTL = 90 * 24 * time.Hour
)

var lookupUser = getUser

// newDCRHandler wraps handleClientRegistration with mcpkit/netsec's bounded
// per-IP token-bucket rate limiter and OAuth request body-size cap.
func newDCRHandler(limiter *netsec.IPRateLimiter, hops int, logger *slog.Logger) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return limiter.Middleware("dcr", 60,
		netsec.WithTrustedProxyHops(hops),
		netsec.WithOnRateLimited(func(r *http.Request, bucket, remoteIP string) {
			telemetry.RequestLogger(r,
				telemetry.WithBaseLogger(logger),
				telemetry.WithTrustedProxyHops(hops),
			).Warn("DCR rate limit exceeded",
				"event", "rate_limited",
				"bucket", bucket,
				"remoteIP", remoteIP,
			)
		}),
	)(netsec.MaxBodyBytes(netsec.DefaultMaxOAuthRequestBodyBytes)(http.HandlerFunc(handleClientRegistration)))
}

// handleClientRegistration implements RFC 7591 Dynamic Client Registration for
// public/PKCE clients (e.g. Gemini Spark). It issues an opaque client_id with no
// secret and persists the client's redirect_uris so the authorize flow can
// validate them — the DCR analogue of fetching a CIMD document. Registration is
// open (unauthenticated) per RFC 7591; abuse is bounded by per-IP rate limiting,
// strict redirect_uri validation, a 90-day TTL, and the public-client-only policy.
func handleClientRegistration(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Content-Type", "application/json")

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
	IDToken             string `json:"id_token"`
	ClientID            string `json:"client_id"`
	RedirectURI         string `json:"redirect_uri"`
	CodeChallenge       string `json:"code_challenge"`
	CodeChallengeMethod string `json:"code_challenge_method,omitempty"`
}

// isValidPKCEChallenge verifies that challenge is a well-formed RFC 7636 S256
// base64url (unpadded) code challenge (43-128 URL-safe characters).
func isValidPKCEChallenge(challenge string) bool {
	if len(challenge) < 43 || len(challenge) > 128 {
		return false
	}
	for i := 0; i < len(challenge); i++ {
		c := challenge[i]
		isValid := (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_'
		if !isValid {
			return false
		}
	}
	return true
}

// verifyPKCEVerifier validates an RFC 7636 S256 code_verifier against the
// stored code_challenge using constant-time comparison.
func verifyPKCEVerifier(verifier, storedChallenge string) bool {
	if verifier == "" || storedChallenge == "" {
		return false
	}
	hash := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(hash[:])
	return subtle.ConstantTimeCompare([]byte(computed), []byte(storedChallenge)) == 1
}

// isVerifiedPreRegEmail returns the normalized non-empty email from Firebase
// ID token claims only when the token explicitly asserts email_verified=true.
// This prevents unverified Firebase accounts from claiming pre-registered records.
func isVerifiedPreRegEmail(claims map[string]any) (string, bool) {
	if claims == nil {
		return "", false
	}
	email, ok := claims["email"].(string)
	if !ok {
		return "", false
	}
	email = strings.TrimSpace(email)
	if email == "" {
		return "", false
	}
	verified, ok := claims["email_verified"].(bool)
	if !ok || !verified {
		return "", false
	}
	return email, true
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

	// Enforce OAuth 2.1 S256 PKCE on all authorization requests.
	if payload.CodeChallengeMethod != "" && payload.CodeChallengeMethod != "S256" {
		log.Printf("[OAuth] Rejected callback for client %q: unsupported code_challenge_method=%q", payload.ClientID, payload.CodeChallengeMethod)
		http.Error(w, "Only S256 PKCE code_challenge_method is supported", http.StatusBadRequest)
		return
	}
	if !isValidPKCEChallenge(payload.CodeChallenge) {
		log.Printf("[OAuth] Rejected callback for client %q: missing or invalid PKCE S256 code_challenge", payload.ClientID)
		http.Error(w, "Missing or invalid PKCE S256 code_challenge", http.StatusBadRequest)
		return
	}

	if firebaseAuth == nil || firestoreClient == nil {
		http.Error(w, "OAuth authentication is unavailable in local auth-bypass mode", http.StatusServiceUnavailable)
		return
	}

	// 1. Verify User ID Token came from our authorized Firebase Frontend SPA
	decodedToken, err := firebaseAuth.VerifyIDToken(r.Context(), payload.IDToken)
	if err != nil {
		log.Printf("[OAuth] ID Token verification failed: %v", err)
		http.Error(w, "Unauthorized user session", http.StatusUnauthorized)
		return
	}

	// 1.5 & 2. Run user authorization lookup (including pre-registration
	// activation) and client metadata validation (CIMD HTTPS or DCR Firestore)
	// concurrently since they touch independent resources.
	var (
		user       *User
		userErr    error
		clientMeta *ClientIDMetadata
		clientErr  error
		cbWG       sync.WaitGroup
	)
	cbWG.Add(2)
	go func() {
		defer cbWG.Done()
		u, err := getUser(r.Context(), decodedToken.UID)
		if err != nil {
			if verifiedEmail, ok := isVerifiedPreRegEmail(decodedToken.Claims); ok {
				query := firestoreClient.Collection("authorized_users").Where("email", "==", verifiedEmail).Where("uid", "==", "").Documents(r.Context())
				doc, qErr := query.Next()
				if qErr == nil {
					if _, uErr := doc.Ref.Update(r.Context(), []firestore.Update{
						{Path: "uid", Value: decodedToken.UID},
						{Path: "active", Value: true},
					}); uErr == nil {
						var activated User
						if dErr := doc.DataTo(&activated); dErr == nil {
							activated.UID = decodedToken.UID
							activated.Active = true
							u, err = &activated, nil
							log.Printf("[OAuth] Pre-registered user %q (%s) activated on first login", decodedToken.UID, activated.Email)
						}
					} else {
						log.Printf("[OAuth] Failed to activate pre-registered user %q: %v", verifiedEmail, uErr)
					}
				}
			} else {
				log.Printf("[OAuth] Skipping pre-registration email lookup for UID %q: missing or unverified email claim", decodedToken.UID)
			}
		}
		user, userErr = u, err
	}()
	go func() {
		defer cbWG.Done()
		clientMeta, clientErr = resolveClient(r.Context(), payload.ClientID)
	}()
	cbWG.Wait()

	if userErr != nil || !user.Active {
		log.Printf("[OAuth] User %q not authorized or inactive", decodedToken.UID)
		http.Error(w, "User not authorized", http.StatusForbidden)
		return
	}

	userEmail, _ := decodedToken.Claims["email"].(string)
	log.Printf("[OAuth] Authenticated session for user %q (%s)", decodedToken.UID, userEmail)

	if clientErr != nil {
		log.Printf("[OAuth] Client validation failed for %s: %v", payload.ClientID, clientErr)
		http.Error(w, "Client validation failed", http.StatusForbidden)
		return
	}

	// 3. Confirm requested Redirect URI is explicitly authorized (RFC 8252 loopback port-agnostic)
	if !authutil.ClientAllowsRedirectURI(clientMeta.RedirectURIs, payload.RedirectURI) {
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
	key := strings.TrimSpace(os.Getenv("JWT_SIGNING_KEY"))
	if key == "" {
		if os.Getenv("K_SERVICE") != "" {
			log.Fatal("[Auth] FATAL: Running in production (K_SERVICE is set) without JWT_SIGNING_KEY environment variable!")
		}
		// Never fall back to a static hardcoded secret. Generate a per-process
		// cryptographically random key for unit tests and AUTH_BYPASS mode;
		// validateAuthConfig enforces an explicit JWT_SIGNING_KEY for real
		// server runs when AUTH_BYPASS != "true".
		buf := make([]byte, 32)
		if _, err := rand.Read(buf); err != nil {
			log.Fatalf("[Auth] FATAL: Failed to generate ephemeral signing key: %v", err)
		}
		return hex.EncodeToString(buf)
	}
	return key
}

// validateAuthConfig enforces that JWT_SIGNING_KEY is explicitly configured
// whenever the server runs with authentication enabled (AUTH_BYPASS != "true").
func validateAuthConfig(authBypass bool) error {
	if authBypass {
		return nil
	}
	if strings.TrimSpace(os.Getenv("JWT_SIGNING_KEY")) == "" {
		return errors.New("JWT_SIGNING_KEY environment variable is required when AUTH_BYPASS is not set to \"true\"")
	}
	return nil
}

// userCacheEntry caches user active state and token_version for up to userCacheTTL.
type userCacheEntry struct {
	active       bool
	tokenVersion int
	expiresAt    time.Time
}

// userLookupFlight deduplicates concurrent Firestore revocation lookups for
// the same UID when a 60s userCache entry expires under burst traffic.
type userLookupFlight struct {
	done  chan struct{}
	entry userCacheEntry
	err   error
}

var (
	userCacheMu         sync.RWMutex
	userCache           = make(map[string]userCacheEntry)
	userLookupFlights   = make(map[string]*userLookupFlight)
	userCacheTTL        = 60 * time.Second
	maxUserCacheEntries = 4096
)

// putUserCacheLocked inserts entry into userCache while keeping total entries
// bounded by maxUserCacheEntries (first sweeping expired entries, then evicting
// the earliest-expiring entry if still at capacity). Caller must hold userCacheMu.
func putUserCacheLocked(uid string, entry userCacheEntry, now time.Time) {
	if _, exists := userCache[uid]; !exists && maxUserCacheEntries > 0 && len(userCache) >= maxUserCacheEntries {
		for k, v := range userCache {
			if now.After(v.expiresAt) {
				delete(userCache, k)
			}
		}
		if len(userCache) >= maxUserCacheEntries {
			var oldestKey string
			var oldestExp time.Time
			first := true
			for k, v := range userCache {
				if first || v.expiresAt.Before(oldestExp) {
					oldestKey = k
					oldestExp = v.expiresAt
					first = false
				}
			}
			if oldestKey != "" {
				delete(userCache, oldestKey)
			}
		}
	}
	userCache[uid] = entry
}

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

// revocationUserLookup allows unit tests to inject user lookup behavior into
// validateUserRevocation without requiring a live Firestore client.
// In production it remains nil and validateUserRevocation uses lookupUser.
var revocationUserLookup func(ctx context.Context, uid string) (*User, error)

// validateUserRevocation checks if a user is active and whether their token version
// has been revoked (e.g. tokenVersion in JWT < tokenVersion in Firestore).
// It caches the user state in-memory for up to userCacheTTL (60s) with per-UID
// singleflight deduplication and a bounded cache size so expiry bursts never
// stampede Firestore or grow memory unboundedly.
func validateUserRevocation(ctx context.Context, uid string, tokenVersion int) (bool, string) {
	if uid == "" {
		return false, "Missing user identifier in token claims"
	}

	now := time.Now()
	userCacheMu.RLock()
	entry, found := userCache[uid]
	userCacheMu.RUnlock()

	if !found || now.After(entry.expiresAt) {
		lookup := revocationUserLookup
		if lookup == nil {
			// In unit tests without Firestore initialized, allow cryptographically valid tokens.
			if firestoreClient == nil {
				return true, ""
			}
			lookup = lookupUser
		}

		// Singleflight: check cache again under write lock, or join an in-flight lookup for uid.
		userCacheMu.Lock()
		if cached, ok := userCache[uid]; ok && !now.After(cached.expiresAt) {
			entry = cached
			userCacheMu.Unlock()
		} else if existing, inFlight := userLookupFlights[uid]; inFlight {
			userCacheMu.Unlock()
			select {
			case <-existing.done:
				if existing.err != nil {
					return false, "Unable to verify user authorization"
				}
				entry = existing.entry
			case <-ctx.Done():
				return false, "Unable to verify user authorization"
			}
		} else {
			flight := &userLookupFlight{done: make(chan struct{})}
			userLookupFlights[uid] = flight
			userCacheMu.Unlock()

			// Detach cancellation so one aborted request cannot poison sibling waiters,
			// while still bounding the upstream Firestore call.
			lookupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			user, err := lookup(lookupCtx, uid)
			cancel()

			if err != nil {
				log.Printf("[Auth] Rejecting user %s: Firestore lookup failed during revocation check: %v", uid, err)
				flight.err = err
			} else {
				finishedAt := time.Now()
				flight.entry = userCacheEntry{
					active:       user.Active,
					tokenVersion: user.TokenVersion,
					expiresAt:    finishedAt.Add(userCacheTTL),
				}
			}

			userCacheMu.Lock()
			if flight.err == nil {
				putUserCacheLocked(uid, flight.entry, time.Now())
			}
			delete(userLookupFlights, uid)
			close(flight.done)
			userCacheMu.Unlock()

			if flight.err != nil {
				return false, "Unable to verify user authorization"
			}
			entry = flight.entry
		}
	}

	if !entry.active {
		return false, "User account is inactive or revoked"
	}
	if tokenVersion < entry.tokenVersion {
		return false, "Token has been revoked by a security update"
	}

	return true, ""
}

const refreshTokensCollection = "mcp_refresh_tokens"

var (
	errOAuthStoreUnavailable = errors.New("oauth backing store unavailable")
	errAuthCodeNotFound      = errors.New("authorization code not found")
	errRefreshTokenNotFound  = errors.New("refresh token not found or already used")

	// Package-level hooks for OAuth persistence operations so unit tests can
	// verify transactional single-use code redemption and refresh rotation
	// without requiring a live Firestore client.
	redeemAuthCode      = redeemAuthCodeFirestore
	storeRefreshToken   = storeRefreshTokenFirestore
	consumeRefreshToken = consumeRefreshTokenFirestore
)

// redeemAuthCodeFirestore atomically reads and deletes a single-use OAuth
// authorization code inside a Firestore transaction, preventing concurrent
// token requests from redeeming the same code more than once.
func redeemAuthCodeFirestore(ctx context.Context, code string) (map[string]any, error) {
	if firestoreClient == nil {
		return nil, errOAuthStoreUnavailable
	}
	docRef := firestoreClient.Collection("mcp_auth_codes").Doc(code)
	var data map[string]any
	err := firestoreClient.RunTransaction(ctx, func(_ context.Context, tx *firestore.Transaction) error {
		snap, err := tx.Get(docRef)
		if err != nil {
			return err
		}
		if !snap.Exists() {
			return errAuthCodeNotFound
		}
		data = snap.Data()
		return tx.Delete(docRef)
	})
	if err != nil {
		return nil, err
	}
	return data, nil
}

// storeRefreshTokenFirestore records a newly issued refresh token JTI in
// Firestore (with TTL target expires_at) to enable single-use rotation.
func storeRefreshTokenFirestore(ctx context.Context, jti, userUID, clientID string, expiresAt time.Time) error {
	if firestoreClient == nil {
		return nil
	}
	_, err := firestoreClient.Collection(refreshTokensCollection).Doc(jti).Set(ctx, map[string]any{
		"user_uid":   userUID,
		"client_id":  clientID,
		"expires_at": expiresAt,
		"created_at": time.Now(),
	})
	return err
}

// consumeRefreshTokenFirestore atomically verifies and deletes a refresh token
// JTI inside a Firestore transaction so each refresh token can be exchanged
// at most once (OAuth 2.1 sender-constrained / rotating refresh tokens).
func consumeRefreshTokenFirestore(ctx context.Context, jti, userUID, clientID string) error {
	if firestoreClient == nil {
		return nil
	}
	if jti == "" {
		return errRefreshTokenNotFound
	}
	docRef := firestoreClient.Collection(refreshTokensCollection).Doc(jti)
	return firestoreClient.RunTransaction(ctx, func(_ context.Context, tx *firestore.Transaction) error {
		snap, err := tx.Get(docRef)
		if err != nil {
			return err
		}
		if !snap.Exists() {
			return errRefreshTokenNotFound
		}
		data := snap.Data()
		storedUID, _ := data["user_uid"].(string)
		storedClient, _ := data["client_id"].(string)
		if storedUID != userUID || storedClient != clientID {
			return errRefreshTokenNotFound
		}
		if exp, ok := data["expires_at"].(time.Time); ok && time.Now().After(exp) {
			_ = tx.Delete(docRef)
			return errRefreshTokenNotFound
		}
		return tx.Delete(docRef)
	})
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

// generateRefreshJWT mints a signed refresh JWT carrying a unique jti claim
// for single-use rotation tracking.
func generateRefreshJWT(user *User, clientID, issuer string, duration time.Duration) (string, string, time.Time, error) {
	jti := generateRandomString(32)
	expiresAt := time.Now().Add(duration)
	claims := jwt.MapClaims{
		"jti":       jti,
		"sub":       user.UID,
		"client_id": clientID,
		"scopes":    user.Scopes,
		"roles":     user.Roles,
		"tv":        user.TokenVersion,
		"iss":       issuer,
		"type":      "refresh",
		"iat":       time.Now().Unix(),
		"exp":       expiresAt.Unix(),
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString(jwtSigningKey)
	return signed, jti, expiresAt, err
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

	// Derive issuer via the proxy-hop-aware requestBaseURL helper (honors
	// PUBLIC_BASE_URL and TRUSTED_PROXY_HOPS rather than raw X-Forwarded-Host).
	issuer := requestBaseURL(r)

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
		if codeVerifier == "" {
			log.Printf("[OAuth][token] invalid_request: missing required PKCE code_verifier code=...%s client_id=%q", codeTail, clientID)
			oauthError(http.StatusBadRequest, "invalid_request", "Missing required PKCE code_verifier")
			return
		}

		// 1. Atomically fetch and delete the single-use authorization code via transaction.
		data, err := redeemAuthCode(r.Context(), code)
		if err != nil {
			if errors.Is(err, errOAuthStoreUnavailable) {
				oauthError(http.StatusServiceUnavailable, "temporarily_unavailable", "Authorization code exchange is unavailable in local auth-bypass mode")
				return
			}
			log.Printf("[OAuth][token] invalid_grant: authorization code not found or already redeemed code=...%s client_id=%q: %v", codeTail, clientID, err)
			oauthError(http.StatusBadRequest, "invalid_grant", "Invalid or expired authorization code")
			return
		}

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

		// 4. Require and verify PKCE S256 Challenge (no downgrade permitted).
		storedChallenge, _ := data["code_challenge"].(string)
		if !isValidPKCEChallenge(storedChallenge) {
			log.Printf("[OAuth][token] invalid_grant: authorization code missing valid PKCE code_challenge code=...%s client_id=%q", codeTail, clientID)
			oauthError(http.StatusBadRequest, "invalid_grant", "Authorization code missing valid PKCE challenge")
			return
		}
		if !verifyPKCEVerifier(codeVerifier, storedChallenge) {
			log.Printf("[OAuth][token] invalid_grant: PKCE verifier mismatch code=...%s client_id=%q verifier_len=%d", codeTail, clientID, len(codeVerifier))
			oauthError(http.StatusBadRequest, "invalid_grant", "Invalid PKCE code_verifier")
			return
		}

		userUID, _ := data["user_uid"].(string)

		// Re-fetch user to get latest scopes/roles
		user, err := lookupUser(r.Context(), userUID)
		if err != nil || !user.Active {
			log.Printf("[OAuth][token] invalid_grant: user not authorized or inactive code=...%s user_uid=%q err=%v", codeTail, userUID, err)
			oauthError(http.StatusForbidden, "invalid_grant", "User not authorized or inactive")
			return
		}

		log.Printf("[OAuth][token] authorization_code exchange succeeded code=...%s client_id=%q user_uid=%q", codeTail, clientID, userUID)

		// 5. Generate Access Token & rotating Refresh Token (JWTs)
		accessToken, err := generateJWT(user, clientID, issuer, 1*time.Hour, "access")
		if err != nil {
			log.Printf("[OAuth] Access Token generation failed: %v", err)
			oauthError(http.StatusInternalServerError, "server_error", "Failed to generate access token")
			return
		}

		refreshToken, refreshJTI, refreshExp, err := generateRefreshJWT(user, clientID, issuer, 30*24*time.Hour)
		if err != nil {
			log.Printf("[OAuth] Refresh Token generation failed: %v", err)
			oauthError(http.StatusInternalServerError, "server_error", "Failed to generate refresh token")
			return
		}
		if err := storeRefreshToken(r.Context(), refreshJTI, user.UID, clientID, refreshExp); err != nil {
			log.Printf("[OAuth] Failed to persist refresh token jti for user=%q: %v", user.UID, err)
			oauthError(http.StatusInternalServerError, "server_error", "Failed to persist refresh token")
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
		tokenClientID, _ := claims["client_id"].(string)
		if tokenClientID == "" {
			oauthError(http.StatusBadRequest, "invalid_grant", "Refresh token missing client_id claim")
			return
		}
		if clientID != "" && clientID != tokenClientID {
			log.Printf("[OAuth][token] invalid_grant: refresh token client_id mismatch user_uid=%q token_client=%q request_client=%q", userUID, tokenClientID, clientID)
			oauthError(http.StatusBadRequest, "invalid_grant", "Client ID mismatch")
			return
		}
		effectiveClientID := tokenClientID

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

		// Atomically consume the refresh token JTI so replayed tokens are rejected.
		refreshJTI, _ := claims["jti"].(string)
		if err := consumeRefreshToken(r.Context(), refreshJTI, userUID, effectiveClientID); err != nil {
			log.Printf("[OAuth][token] invalid_grant: refresh token already used or invalid user_uid=%q client_id=%q: %v", userUID, effectiveClientID, err)
			oauthError(http.StatusBadRequest, "invalid_grant", "Refresh token has already been used or revoked")
			return
		}

		// Generate fresh Access Token and rotated Refresh Token
		accessToken, err := generateJWT(user, effectiveClientID, issuer, 1*time.Hour, "access")
		if err != nil {
			oauthError(http.StatusInternalServerError, "server_error", "Failed to generate access token")
			return
		}

		newRefreshToken, newJTI, newRefreshExp, err := generateRefreshJWT(user, effectiveClientID, issuer, 30*24*time.Hour)
		if err != nil {
			oauthError(http.StatusInternalServerError, "server_error", "Failed to generate refresh token")
			return
		}
		if err := storeRefreshToken(r.Context(), newJTI, user.UID, effectiveClientID, newRefreshExp); err != nil {
			log.Printf("[OAuth] Failed to persist rotated refresh token jti for user=%q: %v", user.UID, err)
			oauthError(http.StatusInternalServerError, "server_error", "Failed to persist refresh token")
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
			// A token was present but failed validation — log structured, redacted
			// diagnostics without dumping raw Authorization/Cookie headers.
			telemetry.RequestLogger(r, telemetry.WithTrustedProxyHops(trustedProxyHops)).Warn("oauth rejected: invalid or expired token",
				"event", "oauth_rejected",
				"reason", "invalid_token",
				"method", r.Method,
				"has_auth_header", authHeader != "",
				"user_agent", r.UserAgent(),
				"error", err,
			)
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
			if !authutil.MatchesAnyResource(audClaims,
				baseURL+"/mcp",
				baseURL+"/sse",
				baseURL+a2aBasePath,
				baseURL,
			) {
				telemetry.RequestLogger(r, telemetry.WithTrustedProxyHops(trustedProxyHops)).Warn("oauth rejected: token audience mismatch",
					"event", "oauth_rejected",
					"reason", "audience_mismatch",
					"method", r.Method,
					"sub", sub,
					"audience", audClaims,
					"expected_base_url", baseURL,
				)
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
