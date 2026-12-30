package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// makeTestToken signs a token with the specified method, key, and claims.
func makeTestToken(method jwt.SigningMethod, key any, claims jwt.MapClaims) string {
	token := jwt.NewWithClaims(method, claims)
	s, err := token.SignedString(key)
	if err != nil {
		panic(err)
	}
	return s
}

func TestOAuthMiddleware_SecurityAndAlgorithmPinning(t *testing.T) {
	innerHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, ok := ClaimsFromContext(r.Context())
		if !ok {
			t.Error("expected claims in context")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"sub":    claims["sub"],
		})
	})

	secured := oauthMiddleware(innerHandler)

	t.Run("valid HS256 access token succeeds", func(t *testing.T) {
		validToken := makeTestToken(jwt.SigningMethodHS256, jwtSigningKey, jwt.MapClaims{
			"sub":    "valid-user",
			"type":   "access",
			"scopes": []string{"lexicon:read"},
			"exp":    time.Now().Add(10 * time.Minute).Unix(),
			"iat":    time.Now().Unix(),
		})

		req := httptest.NewRequest("GET", "/sse", nil)
		req.Header.Set("Authorization", "Bearer "+validToken)
		w := httptest.NewRecorder()

		secured.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("missing token returns 401 with RFC 9728 header", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/sse", nil)
		w := httptest.NewRecorder()

		secured.ServeHTTP(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 Unauthorized, got %d", w.Code)
		}
		wwwAuth := w.Header().Get("WWW-Authenticate")
		if !strings.Contains(wwwAuth, "resource_metadata=") {
			t.Errorf("expected WWW-Authenticate header to contain resource_metadata pointer, got: %s", wwwAuth)
		}
	})

	t.Run("alg:none token is strictly rejected", func(t *testing.T) {
		noneToken := makeTestToken(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, jwt.MapClaims{
			"sub":    "attacker",
			"type":   "access",
			"scopes": []string{"lexicon:read", "audio:generate"},
			"exp":    time.Now().Add(10 * time.Minute).Unix(),
		})

		req := httptest.NewRequest("GET", "/sse", nil)
		req.Header.Set("Authorization", "Bearer "+noneToken)
		w := httptest.NewRecorder()

		secured.ServeHTTP(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 Unauthorized for alg:none, got %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("RS256 asymmetric token is strictly rejected (algorithm confusion prevention)", func(t *testing.T) {
		rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatalf("failed to generate RSA key: %v", err)
		}

		rsToken := makeTestToken(jwt.SigningMethodRS256, rsaKey, jwt.MapClaims{
			"sub":    "attacker",
			"type":   "access",
			"scopes": []string{"lexicon:read"},
			"exp":    time.Now().Add(10 * time.Minute).Unix(),
		})

		req := httptest.NewRequest("GET", "/sse", nil)
		req.Header.Set("Authorization", "Bearer "+rsToken)
		w := httptest.NewRecorder()

		secured.ServeHTTP(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 Unauthorized for RS256 token, got %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("HS384 / HS512 token rejected by WithValidMethods filter", func(t *testing.T) {
		hs512Token := makeTestToken(jwt.SigningMethodHS512, jwtSigningKey, jwt.MapClaims{
			"sub":    "user",
			"type":   "access",
			"scopes": []string{"lexicon:read"},
			"exp":    time.Now().Add(10 * time.Minute).Unix(),
		})

		req := httptest.NewRequest("GET", "/sse", nil)
		req.Header.Set("Authorization", "Bearer "+hs512Token)
		w := httptest.NewRecorder()

		secured.ServeHTTP(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 Unauthorized for HS512 token, got %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("token signed with wrong key is rejected", func(t *testing.T) {
		wrongKeyToken := makeTestToken(jwt.SigningMethodHS256, []byte("wrong-signing-key-01234567890123"), jwt.MapClaims{
			"sub":    "user",
			"type":   "access",
			"scopes": []string{"lexicon:read"},
			"exp":    time.Now().Add(10 * time.Minute).Unix(),
		})

		req := httptest.NewRequest("GET", "/sse", nil)
		req.Header.Set("Authorization", "Bearer "+wrongKeyToken)
		w := httptest.NewRecorder()

		secured.ServeHTTP(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 Unauthorized for wrong key, got %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("expired token is rejected", func(t *testing.T) {
		expiredToken := makeTestToken(jwt.SigningMethodHS256, jwtSigningKey, jwt.MapClaims{
			"sub":    "user",
			"type":   "access",
			"scopes": []string{"lexicon:read"},
			"exp":    time.Now().Add(-10 * time.Minute).Unix(), // in the past
		})

		req := httptest.NewRequest("GET", "/sse", nil)
		req.Header.Set("Authorization", "Bearer "+expiredToken)
		w := httptest.NewRecorder()

		secured.ServeHTTP(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 Unauthorized for expired token, got %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("refresh token presented as access token is rejected", func(t *testing.T) {
		refreshToken := makeTestToken(jwt.SigningMethodHS256, jwtSigningKey, jwt.MapClaims{
			"sub":    "user",
			"type":   "refresh", // type mismatch for access endpoint
			"scopes": []string{"lexicon:read"},
			"exp":    time.Now().Add(10 * time.Minute).Unix(),
		})

		req := httptest.NewRequest("GET", "/sse", nil)
		req.Header.Set("Authorization", "Bearer "+refreshToken)
		w := httptest.NewRecorder()

		secured.ServeHTTP(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 Unauthorized for refresh token used as access token, got %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("token in query param fallback works", func(t *testing.T) {
		validToken := makeTestToken(jwt.SigningMethodHS256, jwtSigningKey, jwt.MapClaims{
			"sub":    "query-param-user",
			"type":   "access",
			"scopes": []string{"lexicon:read"},
			"exp":    time.Now().Add(10 * time.Minute).Unix(),
		})

		req := httptest.NewRequest("GET", "/sse?token="+validToken, nil)
		w := httptest.NewRecorder()

		secured.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("expected 200 OK for token in query parameter, got %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("matching RFC 8707 audience succeeds and mismatched audience is rejected", func(t *testing.T) {
		goodAudToken := makeTestToken(jwt.SigningMethodHS256, jwtSigningKey, jwt.MapClaims{
			"sub":    "aud-user",
			"type":   "access",
			"aud":    "https://candir.mithlond.com/mcp",
			"scopes": []string{"lexicon:read"},
			"exp":    time.Now().Add(10 * time.Minute).Unix(),
		})
		reqGood := httptest.NewRequest("POST", "/mcp", nil)
		reqGood.Host = "candir.mithlond.com"
		wGood := httptest.NewRecorder()
		reqGood.Header.Set("Authorization", "Bearer "+goodAudToken)
		secured.ServeHTTP(wGood, reqGood)
		if wGood.Code != http.StatusOK {
			t.Fatalf("oauthMiddleware(matching aud) status = %d, want 200: %s", wGood.Code, wGood.Body.String())
		}

		badAudToken := makeTestToken(jwt.SigningMethodHS256, jwtSigningKey, jwt.MapClaims{
			"sub":    "aud-user",
			"type":   "access",
			"aud":    "https://other-server.example/mcp",
			"scopes": []string{"lexicon:read"},
			"exp":    time.Now().Add(10 * time.Minute).Unix(),
		})
		reqBad := httptest.NewRequest("POST", "/mcp", nil)
		reqBad.Host = "candir.mithlond.com"
		reqBad.Header.Set("Authorization", "Bearer "+badAudToken)
		wBad := httptest.NewRecorder()
		secured.ServeHTTP(wBad, reqBad)
		if wBad.Code != http.StatusUnauthorized {
			t.Fatalf("oauthMiddleware(mismatched aud) status = %d, want 401: %s", wBad.Code, wBad.Body.String())
		}
	})
}

func TestOAuthMiddleware_TokenVersionRevocation(t *testing.T) {
	innerHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	secured := oauthMiddleware(innerHandler)

	t.Run("token with matching token_version succeeds", func(t *testing.T) {
		userCacheMu.Lock()
		userCache["user-v1"] = userCacheEntry{
			active:       true,
			tokenVersion: 1,
			expiresAt:    time.Now().Add(1 * time.Hour),
		}
		userCacheMu.Unlock()

		token := makeTestToken(jwt.SigningMethodHS256, jwtSigningKey, jwt.MapClaims{
			"sub":    "user-v1",
			"type":   "access",
			"tv":     1,
			"scopes": []string{"lexicon:read"},
			"exp":    time.Now().Add(10 * time.Minute).Unix(),
		})

		req := httptest.NewRequest("GET", "/sse", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()

		secured.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("expected 200 OK for matching token_version, got %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("missing tv claim is treated as version 0 (backward-compatible)", func(t *testing.T) {
		userCacheMu.Lock()
		userCache["legacy-user"] = userCacheEntry{
			active:       true,
			tokenVersion: 0,
			expiresAt:    time.Now().Add(1 * time.Hour),
		}
		userCacheMu.Unlock()

		legacyToken := makeTestToken(jwt.SigningMethodHS256, jwtSigningKey, jwt.MapClaims{
			"sub":  "legacy-user",
			"type": "access",
			// No 'tv' claim
			"scopes": []string{"lexicon:read"},
			"exp":    time.Now().Add(10 * time.Minute).Unix(),
		})

		req := httptest.NewRequest("GET", "/sse", nil)
		req.Header.Set("Authorization", "Bearer "+legacyToken)
		w := httptest.NewRecorder()

		secured.ServeHTTP(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("expected 200 OK for legacy token without tv claim, got %d: %s", w.Code, w.Body.String())
		}
	})

	t.Run("revoked token (version mismatch) is rejected with 401", func(t *testing.T) {
		userCacheMu.Lock()
		// User has been revoked / bumped to version 2
		userCache["revoked-user"] = userCacheEntry{
			active:       true,
			tokenVersion: 2,
			expiresAt:    time.Now().Add(1 * time.Hour),
		}
		userCacheMu.Unlock()

		oldToken := makeTestToken(jwt.SigningMethodHS256, jwtSigningKey, jwt.MapClaims{
			"sub":    "revoked-user",
			"type":   "access",
			"tv":     1, // Stale version 1 < current version 2
			"scopes": []string{"lexicon:read"},
			"exp":    time.Now().Add(10 * time.Minute).Unix(),
		})

		req := httptest.NewRequest("GET", "/sse", nil)
		req.Header.Set("Authorization", "Bearer "+oldToken)
		w := httptest.NewRecorder()

		secured.ServeHTTP(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 Unauthorized for revoked token version, got %d", w.Code)
		}
		if !strings.Contains(w.Body.String(), "revoked") {
			t.Errorf("expected revocation error description in response, got: %s", w.Body.String())
		}
	})

	t.Run("deactivated user is rejected with 401", func(t *testing.T) {
		userCacheMu.Lock()
		userCache["deactivated-user"] = userCacheEntry{
			active:       false,
			tokenVersion: 0,
			expiresAt:    time.Now().Add(1 * time.Hour),
		}
		userCacheMu.Unlock()

		token := makeTestToken(jwt.SigningMethodHS256, jwtSigningKey, jwt.MapClaims{
			"sub":    "deactivated-user",
			"type":   "access",
			"tv":     0,
			"scopes": []string{"lexicon:read"},
			"exp":    time.Now().Add(10 * time.Minute).Unix(),
		})

		req := httptest.NewRequest("GET", "/sse", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()

		secured.ServeHTTP(w, req)

		if w.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401 Unauthorized for deactivated user, got %d", w.Code)
		}
		if !strings.Contains(w.Body.String(), "inactive or revoked") {
			t.Errorf("expected inactive error description in response, got: %s", w.Body.String())
		}
	})
}

func TestHandleTokenExchange_RefreshTokenRevocation(t *testing.T) {
	origLookup := lookupUser
	t.Cleanup(func() { lookupUser = origLookup })

	lookupUser = func(_ context.Context, uid string) (*User, error) {
		return &User{
			UID:          uid,
			Active:       true,
			Roles:        []string{"user"},
			Scopes:       []string{"lexicon:read"},
			TokenVersion: 2,
		}, nil
	}

	postRefresh := func(refreshToken string) *httptest.ResponseRecorder {
		form := url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {refreshToken},
		}
		req := httptest.NewRequest(http.MethodPost, "/api/oauth/token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		handleTokenExchange(w, req)
		return w
	}

	t.Run("revoked refresh token with stale tv is rejected", func(t *testing.T) {
		staleRefresh := makeTestToken(jwt.SigningMethodHS256, jwtSigningKey, jwt.MapClaims{
			"sub":       "alice",
			"client_id": "mcp-client-test",
			"type":      "refresh",
			"tv":        1, // < user.TokenVersion (2)
			"exp":       time.Now().Add(24 * time.Hour).Unix(),
		})

		w := postRefresh(staleRefresh)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("handleTokenExchange(refresh tv=1 < user tv=2) = %d, want 400 (body: %s)", w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "revoked") {
			t.Errorf("handleTokenExchange(refresh tv=1) body = %q, want substring %q", w.Body.String(), "revoked")
		}
	})

	t.Run("current refresh token with matching tv rotates cleanly", func(t *testing.T) {
		currentRefresh := makeTestToken(jwt.SigningMethodHS256, jwtSigningKey, jwt.MapClaims{
			"sub":       "alice",
			"client_id": "mcp-client-test",
			"type":      "refresh",
			"tv":        2,
			"exp":       time.Now().Add(24 * time.Hour).Unix(),
		})

		w := postRefresh(currentRefresh)
		if w.Code != http.StatusOK {
			t.Fatalf("handleTokenExchange(refresh tv=2 == user tv=2) = %d, want 200 (body: %s)", w.Code, w.Body.String())
		}
		var resp TokenResponse
		if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
			t.Fatalf("decoding TokenResponse failed: %v", err)
		}
		if resp.AccessToken == "" || resp.RefreshToken == "" {
			t.Errorf("handleTokenExchange(refresh tv=2) returned empty tokens: %+v", resp)
		}
	})
}

func TestIsVerifiedPreRegEmail(t *testing.T) {
	tests := []struct {
		name      string
		claims    map[string]any
		wantEmail string
		wantOK    bool
	}{
		{"nil claims", nil, "", false},
		{"missing email", map[string]any{"email_verified": true}, "", false},
		{"empty email", map[string]any{"email": "   ", "email_verified": true}, "", false},
		{"missing email_verified", map[string]any{"email": "elrond@mithlond.com"}, "", false},
		{"unverified email", map[string]any{"email": "elrond@mithlond.com", "email_verified": false}, "", false},
		{"verified email", map[string]any{"email": " elrond@mithlond.com ", "email_verified": true}, "elrond@mithlond.com", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotEmail, gotOK := isVerifiedPreRegEmail(tc.claims)
			if gotEmail != tc.wantEmail || gotOK != tc.wantOK {
				t.Errorf("isVerifiedPreRegEmail(%v) = (%q, %v), want (%q, %v)", tc.claims, gotEmail, gotOK, tc.wantEmail, tc.wantOK)
			}
		})
	}
}

func TestValidateAuthConfig(t *testing.T) {
	t.Run("fails closed when AUTH_BYPASS is false and JWT_SIGNING_KEY unset", func(t *testing.T) {
		t.Setenv("JWT_SIGNING_KEY", "")
		if err := validateAuthConfig(false); err == nil {
			t.Fatal("validateAuthConfig(false) = nil, want error when JWT_SIGNING_KEY unset")
		}
	})

	t.Run("allows unset JWT_SIGNING_KEY when AUTH_BYPASS is true", func(t *testing.T) {
		t.Setenv("JWT_SIGNING_KEY", "")
		if err := validateAuthConfig(true); err != nil {
			t.Fatalf("validateAuthConfig(true) = %v, want nil", err)
		}
	})

	t.Run("succeeds when JWT_SIGNING_KEY is set", func(t *testing.T) {
		t.Setenv("JWT_SIGNING_KEY", "test-secret-key-0123456789abcdef")
		if err := validateAuthConfig(false); err != nil {
			t.Fatalf("validateAuthConfig(false) with key = %v, want nil", err)
		}
	})
}

func TestValidateUserRevocation_FailClosed(t *testing.T) {
	origLookup := revocationUserLookup
	t.Cleanup(func() { revocationUserLookup = origLookup })

	userCacheMu.Lock()
	delete(userCache, "deleted-user")
	delete(userCache, "transient-err-user")
	userCacheMu.Unlock()

	t.Run("fails closed on NotFound error", func(t *testing.T) {
		revocationUserLookup = func(_ context.Context, _ string) (*User, error) {
			return nil, errors.New("rpc error: code = NotFound desc = user deleted")
		}
		valid, reason := validateUserRevocation(context.Background(), "deleted-user", 0)
		if valid {
			t.Fatal("validateUserRevocation(NotFound) = true, want false (fail closed)")
		}
		if reason == "" {
			t.Error("validateUserRevocation(NotFound) returned empty reason")
		}
	})

	t.Run("fails closed on transient Firestore error", func(t *testing.T) {
		revocationUserLookup = func(_ context.Context, _ string) (*User, error) {
			return nil, errors.New("rpc error: code = Unavailable desc = backend timeout")
		}
		valid, reason := validateUserRevocation(context.Background(), "transient-err-user", 0)
		if valid {
			t.Fatal("validateUserRevocation(Unavailable) = true, want false (fail closed)")
		}
		if reason == "" {
			t.Error("validateUserRevocation(Unavailable) returned empty reason")
		}
	})
}

func TestHandleTokenExchange_IssuerIgnoresUntrustedXForwardedHost(t *testing.T) {
	origLookup := lookupUser
	origHops := trustedProxyHops
	t.Cleanup(func() {
		lookupUser = origLookup
		trustedProxyHops = origHops
	})

	trustedProxyHops = 0
	t.Setenv("PUBLIC_BASE_URL", "")
	lookupUser = func(_ context.Context, uid string) (*User, error) {
		return &User{
			UID:          uid,
			Active:       true,
			Roles:        []string{"user"},
			Scopes:       []string{"lexicon:read"},
			TokenVersion: 1,
		}, nil
	}

	refreshTok := makeTestToken(jwt.SigningMethodHS256, jwtSigningKey, jwt.MapClaims{
		"sub":       "alice",
		"client_id": "mcp-client-test",
		"type":      "refresh",
		"tv":        1,
		"exp":       time.Now().Add(24 * time.Hour).Unix(),
	})

	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshTok},
	}
	req := httptest.NewRequest(http.MethodPost, "https://candir.mithlond.com/api/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Forwarded-Host", "evil.attacker.example")
	w := httptest.NewRecorder()
	handleTokenExchange(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("handleTokenExchange() = %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
	var resp TokenResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("decoding TokenResponse failed: %v", err)
	}
	parsed, err := jwtParser.Parse(resp.AccessToken, func(_ *jwt.Token) (any, error) {
		return jwtSigningKey, nil
	})
	if err != nil {
		t.Fatalf("parsing issued access token failed: %v", err)
	}
	claims := parsed.Claims.(jwt.MapClaims)
	if gotIss, _ := claims["iss"].(string); gotIss != "https://candir.mithlond.com" {
		t.Errorf("issued JWT iss = %q, want %q (must ignore untrusted X-Forwarded-Host)", gotIss, "https://candir.mithlond.com")
	}
}

func TestPKCEValidationAndCallbackEnforcement(t *testing.T) {
	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	sum := sha256.Sum256([]byte(verifier))
	validChallenge := base64.RawURLEncoding.EncodeToString(sum[:])

	if !isValidPKCEChallenge(validChallenge) {
		t.Fatalf("isValidPKCEChallenge(%q) = false, want true", validChallenge)
	}
	if !verifyPKCEVerifier(verifier, validChallenge) {
		t.Fatal("verifyPKCEVerifier(valid) = false, want true")
	}
	if verifyPKCEVerifier("wrong-verifier", validChallenge) {
		t.Fatal("verifyPKCEVerifier(wrong) = true, want false")
	}
	for _, bad := range []string{"", "short", "contains spaces and is long enough to exceed 43 chars!!", validChallenge + "="} {
		if isValidPKCEChallenge(bad) {
			t.Errorf("isValidPKCEChallenge(%q) = true, want false", bad)
		}
	}

	// handleAuthCallback must reject missing PKCE challenge and plain method with 400.
	for _, tc := range []struct {
		name string
		body string
	}{
		{"missing code_challenge", `{"id_token":"tok","client_id":"https://c.example/meta.json","redirect_uri":"http://127.0.0.1:9000/cb"}`},
		{"plain code_challenge_method", `{"id_token":"tok","client_id":"https://c.example/meta.json","redirect_uri":"http://127.0.0.1:9000/cb","code_challenge":"` + validChallenge + `","code_challenge_method":"plain"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/oauth/callback", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			handleAuthCallback(w, req)
			if w.Code != http.StatusBadRequest {
				t.Errorf("handleAuthCallback(%s) = %d, want 400 (body: %s)", tc.name, w.Code, w.Body.String())
			}
		})
	}
}

func TestHandleTokenExchange_AtomicAuthCodeAndPKCE(t *testing.T) {
	origRedeem := redeemAuthCode
	origLookup := lookupUser
	origStore := storeRefreshToken
	t.Cleanup(func() {
		redeemAuthCode = origRedeem
		lookupUser = origLookup
		storeRefreshToken = origStore
	})

	verifier := "test-pkce-verifier-0123456789abcdef0123456789abcdef"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	lookupUser = func(_ context.Context, uid string) (*User, error) {
		return &User{UID: uid, Active: true, Roles: []string{"user"}, Scopes: []string{"lexicon:read"}, TokenVersion: 1}, nil
	}
	storeRefreshToken = func(_ context.Context, _, _, _ string, _ time.Time) error { return nil }

	t.Run("rejects missing code_verifier before redemption", func(t *testing.T) {
		called := false
		redeemAuthCode = func(_ context.Context, _ string) (map[string]any, error) {
			called = true
			return nil, errAuthCodeNotFound
		}
		form := url.Values{
			"grant_type": {"authorization_code"},
			"code":       {"code-1"},
			"client_id":  {"client-a"},
		}
		req := httptest.NewRequest(http.MethodPost, "/api/oauth/token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		handleTokenExchange(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("missing code_verifier = %d, want 400", w.Code)
		}
		if called {
			t.Error("redeemAuthCode was called despite missing code_verifier")
		}
	})

	t.Run("rejects stored code with empty code_challenge (no PKCE downgrade)", func(t *testing.T) {
		redeemAuthCode = func(_ context.Context, _ string) (map[string]any, error) {
			return map[string]any{
				"client_id":      "client-a",
				"user_uid":       "alice",
				"redirect_uri":   "http://127.0.0.1/cb",
				"code_challenge": "",
				"expires_at":     time.Now().Add(5 * time.Minute),
			}, nil
		}
		form := url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {"code-empty-challenge"},
			"client_id":     {"client-a"},
			"redirect_uri":  {"http://127.0.0.1/cb"},
			"code_verifier": {verifier},
		}
		req := httptest.NewRequest(http.MethodPost, "/api/oauth/token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		handleTokenExchange(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("empty stored challenge = %d, want 400 (body: %s)", w.Code, w.Body.String())
		}
	})

	t.Run("concurrent single-use redemption allows exactly one winner", func(t *testing.T) {
		var mu sync.Mutex
		codes := map[string]map[string]any{
			"once-code": {
				"client_id":      "client-a",
				"user_uid":       "alice",
				"redirect_uri":   "http://127.0.0.1/cb",
				"code_challenge": challenge,
				"expires_at":     time.Now().Add(5 * time.Minute),
			},
		}
		redeemAuthCode = func(_ context.Context, c string) (map[string]any, error) {
			mu.Lock()
			defer mu.Unlock()
			d, ok := codes[c]
			if !ok {
				return nil, errAuthCodeNotFound
			}
			delete(codes, c)
			return d, nil
		}

		const workers = 10
		var successes atomic.Int32
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				form := url.Values{
					"grant_type":    {"authorization_code"},
					"code":          {"once-code"},
					"client_id":     {"client-a"},
					"redirect_uri":  {"http://127.0.0.1/cb"},
					"code_verifier": {verifier},
				}
				req := httptest.NewRequest(http.MethodPost, "/api/oauth/token", strings.NewReader(form.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				w := httptest.NewRecorder()
				handleTokenExchange(w, req)
				if w.Code == http.StatusOK {
					successes.Add(1)
				}
			}()
		}
		wg.Wait()
		if got := successes.Load(); got != 1 {
			t.Errorf("concurrent single-use code redemptions succeeded %d times, want exactly 1", got)
		}
	})
}

func TestHandleTokenExchange_RefreshClientBindingAndRotation(t *testing.T) {
	origLookup := lookupUser
	origStore := storeRefreshToken
	origConsume := consumeRefreshToken
	t.Cleanup(func() {
		lookupUser = origLookup
		storeRefreshToken = origStore
		consumeRefreshToken = origConsume
	})

	lookupUser = func(_ context.Context, uid string) (*User, error) {
		return &User{UID: uid, Active: true, Roles: []string{"user"}, Scopes: []string{"lexicon:read"}, TokenVersion: 1}, nil
	}

	var mu sync.Mutex
	activeJTIs := map[string]string{} // jti -> clientID
	storeRefreshToken = func(_ context.Context, jti, _, clientID string, _ time.Time) error {
		mu.Lock()
		defer mu.Unlock()
		activeJTIs[jti] = clientID
		return nil
	}
	consumeRefreshToken = func(_ context.Context, jti, _, clientID string) error {
		mu.Lock()
		defer mu.Unlock()
		cid, ok := activeJTIs[jti]
		if !ok || cid != clientID {
			return errRefreshTokenNotFound
		}
		delete(activeJTIs, jti)
		return nil
	}

	user := &User{UID: "alice", Active: true, Scopes: []string{"lexicon:read"}, Roles: []string{"user"}, TokenVersion: 1}
	rt1, jti1, exp1, err := generateRefreshJWT(user, "client-a", "https://candir.mithlond.com", 24*time.Hour)
	if err != nil {
		t.Fatalf("generateRefreshJWT failed: %v", err)
	}
	_ = storeRefreshToken(context.Background(), jti1, user.UID, "client-a", exp1)

	postRefresh := func(rt, reqClientID string) *httptest.ResponseRecorder {
		form := url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {rt},
		}
		if reqClientID != "" {
			form.Set("client_id", reqClientID)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/oauth/token", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		handleTokenExchange(w, req)
		return w
	}

	// 1. Mismatched client_id is rejected before consuming the JTI.
	wMismatch := postRefresh(rt1, "client-evil")
	if wMismatch.Code != http.StatusBadRequest || !strings.Contains(wMismatch.Body.String(), "Client ID mismatch") {
		t.Fatalf("refresh with mismatched client_id = %d (%s), want 400 Client ID mismatch", wMismatch.Code, wMismatch.Body.String())
	}

	// 2. First valid exchange succeeds and rotates to rt2.
	w1 := postRefresh(rt1, "client-a")
	if w1.Code != http.StatusOK {
		t.Fatalf("first valid refresh = %d (%s), want 200", w1.Code, w1.Body.String())
	}
	var resp1 TokenResponse
	if err := json.NewDecoder(w1.Body).Decode(&resp1); err != nil {
		t.Fatalf("decode resp1: %v", err)
	}
	if resp1.RefreshToken == "" || resp1.RefreshToken == rt1 {
		t.Fatalf("expected rotated refresh token, got %q", resp1.RefreshToken)
	}

	// 3. Replaying rt1 is rejected!
	wReplay := postRefresh(rt1, "client-a")
	if wReplay.Code != http.StatusBadRequest {
		t.Fatalf("replayed refresh token = %d (%s), want 400 invalid_grant", wReplay.Code, wReplay.Body.String())
	}

	// 4. Using rotated rt2 succeeds.
	w2 := postRefresh(resp1.RefreshToken, "client-a")
	if w2.Code != http.StatusOK {
		t.Fatalf("rotated refresh token rt2 = %d (%s), want 200", w2.Code, w2.Body.String())
	}
}

func TestValidateUserRevocation_SingleflightAndBoundedCache(t *testing.T) {
	origLookup := revocationUserLookup
	origCap := maxUserCacheEntries
	t.Cleanup(func() {
		revocationUserLookup = origLookup
		maxUserCacheEntries = origCap
		userCacheMu.Lock()
		userCache = make(map[string]userCacheEntry)
		userLookupFlights = make(map[string]*userLookupFlight)
		userCacheMu.Unlock()
	})

	t.Run("coalesces concurrent cache-miss lookups for the same UID into one backend call", func(t *testing.T) {
		userCacheMu.Lock()
		userCache = make(map[string]userCacheEntry)
		userLookupFlights = make(map[string]*userLookupFlight)
		userCacheMu.Unlock()

		var calls atomic.Int32
		revocationUserLookup = func(_ context.Context, uid string) (*User, error) {
			calls.Add(1)
			time.Sleep(30 * time.Millisecond)
			return &User{UID: uid, Active: true, TokenVersion: 2}, nil
		}

		const concurrency = 24
		var wg sync.WaitGroup
		wg.Add(concurrency)
		start := make(chan struct{})
		errs := make(chan string, concurrency)

		for range concurrency {
			go func() {
				defer wg.Done()
				<-start
				ok, reason := validateUserRevocation(t.Context(), "burst-uid", 2)
				if !ok {
					errs <- reason
				}
			}()
		}
		close(start)
		wg.Wait()
		close(errs)

		for reason := range errs {
			t.Errorf("validateUserRevocation failed: %s", reason)
		}
		if got := calls.Load(); got != 1 {
			t.Errorf("backend lookup called %d times under %d-way burst, want exactly 1 (singleflight)", got, concurrency)
		}
	})

	t.Run("bounds userCache to maxUserCacheEntries", func(t *testing.T) {
		userCacheMu.Lock()
		userCache = make(map[string]userCacheEntry)
		userLookupFlights = make(map[string]*userLookupFlight)
		maxUserCacheEntries = 16
		userCacheMu.Unlock()

		revocationUserLookup = func(_ context.Context, uid string) (*User, error) {
			return &User{UID: uid, Active: true, TokenVersion: 0}, nil
		}

		for i := range 48 {
			uid := "uid-" + string(rune('a'+i%26)) + "-" + string(rune('0'+i/26))
			if ok, reason := validateUserRevocation(t.Context(), uid, 0); !ok {
				t.Fatalf("validateUserRevocation(%q) failed: %s", uid, reason)
			}
		}

		userCacheMu.RLock()
		n := len(userCache)
		userCacheMu.RUnlock()
		if n > 16 {
			t.Errorf("len(userCache) = %d, want <= 16", n)
		}
	})
}
