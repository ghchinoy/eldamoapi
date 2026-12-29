package main

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/ghchinoy/eldamoapi/data"
	"github.com/ghchinoy/eldamoapi/index"
	"golang.org/x/oauth2/google"
)

const (
	defaultEmbedModel    = "gemini-embedding-2-preview"
	defaultEmbedLocation = "us-central1"
	defaultEmbedDims     = 768
	defaultEmbedCacheCap = 512
	embedRequestTimeout  = 5 * time.Second
)

// QueryEmbedder converts a natural-language search query into an embedding vector.
type QueryEmbedder interface {
	EmbedQuery(ctx context.Context, text string) (vec []float32, cacheHit bool, err error)
	ModelName() string
}

var (
	vectorIndex   *index.VectorIndex
	queryEmbedder QueryEmbedder
)

func semanticSearchEnabled() bool {
	return vectorIndex != nil && queryEmbedder != nil
}

func embedModelName() string {
	if m := strings.TrimSpace(os.Getenv("GEMINI_EMBED_MODEL")); m != "" {
		return m
	}
	return defaultEmbedModel
}

func embedLocation() string {
	if loc := strings.TrimSpace(os.Getenv("GEMINI_EMBED_LOCATION")); loc != "" {
		return loc
	}
	return defaultEmbedLocation
}

// initVectorSearch conditionally loads the ELDV v1 quantized vector sidecar
// and initializes the Vertex AI :embedContent query embedder (with a 512-entry
// LRU cache). If ELDAMO_VECTORS_PATH is unset, semantic_search_lexicon cleanly
// self-hides. If configured but corrupt or version/model-mismatched, startup
// logs the failure and keeps semantic search disabled (fail-closed).
func initVectorSearch() {
	vecPath := strings.TrimSpace(os.Getenv("ELDAMO_VECTORS_PATH"))
	if vecPath == "" {
		return
	}

	t0 := time.Now()
	vi, err := index.LoadVectorIndexFile(vecPath)
	if err != nil {
		log.Printf("[Semantic] Disabled — failed to load vector sidecar %q: %v", vecPath, err)
		return
	}

	manifest, err := data.GetManifest()
	if err != nil {
		log.Printf("[Semantic] Disabled — failed to read embedded manifest: %v", err)
		return
	}
	model := embedModelName()
	if err := vi.ValidateAgainst(manifest.EldamoVersion, model, defaultEmbedDims); err != nil {
		log.Printf("[Semantic] Disabled — sidecar validation failed: %v", err)
		return
	}

	project := strings.TrimSpace(os.Getenv("GCP_PROJECT"))
	if project == "" {
		log.Printf("[Semantic] Disabled — GCP_PROJECT must be set to embed queries via Vertex AI")
		return
	}

	client, err := google.DefaultClient(context.Background(), "https://www.googleapis.com/auth/cloud-platform")
	if err != nil {
		log.Printf("[Semantic] Disabled — failed to initialize GCP ADC client: %v", err)
		return
	}
	client.Timeout = embedRequestTimeout

	raw := newVertexQueryEmbedder(client, project, embedLocation(), model, vi.Dims)
	vectorIndex = vi
	queryEmbedder = newCachedQueryEmbedder(raw, defaultEmbedCacheCap)
	log.Printf("[Semantic] Loaded %d vectors (dims=%d, quant=%d, model=%s) from %s in %s",
		vi.Count(), vi.Dims, vi.Quant, model, vecPath, time.Since(t0).Round(time.Millisecond))
}

// ── Vertex AI :embedContent client ───────────────────────────────────────────

type vertexQueryEmbedder struct {
	httpClient *http.Client
	endpoint   string
	model      string
	dims       int
}

func newVertexQueryEmbedder(httpClient *http.Client, project, location, model string, dims int) *vertexQueryEmbedder {
	var host string
	if strings.EqualFold(location, "global") {
		host = "aiplatform.googleapis.com"
	} else {
		host = location + "-aiplatform.googleapis.com"
	}
	endpoint := fmt.Sprintf("https://%s/v1/projects/%s/locations/%s/publishers/google/models/%s:embedContent",
		host, project, location, model)
	return &vertexQueryEmbedder{
		httpClient: httpClient,
		endpoint:   endpoint,
		model:      model,
		dims:       dims,
	}
}

func (e *vertexQueryEmbedder) ModelName() string {
	return e.model
}

func (e *vertexQueryEmbedder) EmbedQuery(ctx context.Context, text string) ([]float32, bool, error) {
	reqPayload := map[string]any{
		"content": map[string]any{
			"parts": []map[string]string{{"text": text}},
		},
		"outputDimensionality": e.dims,
	}
	body, err := json.Marshal(reqPayload)
	if err != nil {
		return nil, false, fmt.Errorf("marshal embedContent request: %w", err)
	}

	callCtx, cancel := context.WithTimeout(ctx, embedRequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, e.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, false, fmt.Errorf("create embedContent request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := e.httpClient.Do(req)
	if err != nil {
		return nil, false, fmt.Errorf("vertex embedContent request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, false, fmt.Errorf("read embedContent response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("vertex embedContent returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes)))
	}

	var parsed struct {
		Embedding struct {
			Values []float32 `json:"values"`
		} `json:"embedding"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil {
		return nil, false, fmt.Errorf("decode embedContent response: %w", err)
	}
	if len(parsed.Embedding.Values) != e.dims {
		return nil, false, fmt.Errorf("vertex embedContent returned %d dims, expected %d", len(parsed.Embedding.Values), e.dims)
	}
	return parsed.Embedding.Values, false, nil
}

// ── Bounded LRU query embedding cache ────────────────────────────────────────

type lruCacheEntry struct {
	key string
	vec []float32
}

type cachedQueryEmbedder struct {
	inner QueryEmbedder
	cap   int

	mu    sync.Mutex
	ll    *list.List
	items map[string]*list.Element
}

func newCachedQueryEmbedder(inner QueryEmbedder, capacity int) *cachedQueryEmbedder {
	if capacity <= 0 {
		capacity = defaultEmbedCacheCap
	}
	return &cachedQueryEmbedder{
		inner: inner,
		cap:   capacity,
		ll:    list.New(),
		items: make(map[string]*list.Element, capacity),
	}
}

func (c *cachedQueryEmbedder) ModelName() string {
	return c.inner.ModelName()
}

func (c *cachedQueryEmbedder) EmbedQuery(ctx context.Context, text string) ([]float32, bool, error) {
	key := strings.ToLower(strings.TrimSpace(text))
	if key == "" {
		return nil, false, fmt.Errorf("query cannot be empty")
	}

	c.mu.Lock()
	if elem, ok := c.items[key]; ok {
		c.ll.MoveToFront(elem)
		vec := elem.Value.(*lruCacheEntry).vec
		c.mu.Unlock()
		return vec, true, nil
	}
	c.mu.Unlock()

	vec, _, err := c.inner.EmbedQuery(ctx, text)
	if err != nil {
		return nil, false, err
	}

	c.mu.Lock()
	if elem, ok := c.items[key]; ok {
		c.ll.MoveToFront(elem)
		elem.Value.(*lruCacheEntry).vec = vec
	} else {
		elem := c.ll.PushFront(&lruCacheEntry{key: key, vec: vec})
		c.items[key] = elem
		if c.ll.Len() > c.cap {
			oldest := c.ll.Back()
			if oldest != nil {
				c.ll.Remove(oldest)
				delete(c.items, oldest.Value.(*lruCacheEntry).key)
			}
		}
	}
	c.mu.Unlock()

	return vec, false, nil
}
