package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestVertexQueryEmbedder_EmbedContent(t *testing.T) {
	var gotPath string
	var gotDims int
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		var body struct {
			OutputDimensionality int `json:"outputDimensionality"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		gotDims = body.OutputDimensionality
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"embedding": map[string]any{
				"values": []float32{0.1, 0.2, 0.3, 0.4},
			},
		})
	}))
	defer ts.Close()

	emb := &vertexQueryEmbedder{
		httpClient: ts.Client(),
		endpoint:   ts.URL + "/v1/projects/p/locations/us-central1/publishers/google/models/gemini-embedding-2-preview:embedContent",
		model:      "gemini-embedding-2-preview",
		dims:       4,
	}

	vec, hit, err := emb.EmbedQuery(context.Background(), "melancholy sunset")
	if err != nil {
		t.Fatalf("EmbedQuery failed: %v", err)
	}
	if hit {
		t.Error("expected cacheHit=false on raw vertexQueryEmbedder")
	}
	if len(vec) != 4 || gotDims != 4 {
		t.Errorf("got len=%d dims=%d, want 4", len(vec), gotDims)
	}
	if gotPath == "" {
		t.Error("expected request path to be recorded")
	}
}

type countingEmbedder struct {
	calls atomic.Int32
	vec   []float32
}

func (c *countingEmbedder) ModelName() string { return "gemini-embedding-2-preview" }

func (c *countingEmbedder) EmbedQuery(_ context.Context, _ string) ([]float32, bool, error) {
	c.calls.Add(1)
	return c.vec, false, nil
}

func TestCachedQueryEmbedder_LRUAndEviction(t *testing.T) {
	inner := &countingEmbedder{vec: []float32{1, 0, 0, 0}}
	cache := newCachedQueryEmbedder(inner, 2)

	// First call misses and invokes inner.
	_, hit, err := cache.EmbedQuery(context.Background(), "Starlight")
	if err != nil || hit || inner.calls.Load() != 1 {
		t.Fatalf("call 1: hit=%v calls=%d err=%v", hit, inner.calls.Load(), err)
	}

	// Normalized repeat ("  starlight ") hits cache without calling inner.
	_, hit, err = cache.EmbedQuery(context.Background(), "  starlight ")
	if err != nil || !hit || inner.calls.Load() != 1 {
		t.Fatalf("call 2: hit=%v calls=%d err=%v", hit, inner.calls.Load(), err)
	}

	// Add 2 more distinct keys to evict "starlight" (capacity=2).
	_, _, _ = cache.EmbedQuery(context.Background(), "sunset")
	_, _, _ = cache.EmbedQuery(context.Background(), "fortress")
	if inner.calls.Load() != 3 {
		t.Fatalf("expected 3 inner calls, got %d", inner.calls.Load())
	}

	// "starlight" was evicted -> misses again.
	_, hit, err = cache.EmbedQuery(context.Background(), "starlight")
	if err != nil || hit || inner.calls.Load() != 4 {
		t.Fatalf("post-eviction call: hit=%v calls=%d err=%v", hit, inner.calls.Load(), err)
	}
}
