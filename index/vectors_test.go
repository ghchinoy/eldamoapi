package index

import (
	"bytes"
	"math"
	"testing"
)

func TestVectorIndex_RoundTripValidationAndSearch(t *testing.T) {
	fixture := []byte(`{"id":"101","word":"macil","language":"q","speech":"n","gloss":"sword"}
{"id":"102","word":"aith","language":"g","speech":"n","gloss":"sword"}
{"id":"103","word":"silme","language":"q","speech":"n","gloss":"starlight"}
{"id":"104","word":"sr-rule","language":"aq","speech":"phonetic-rule","gloss":"[sr] became [ss]"}
`)
	idx, err := NewIndex(fixture)
	if err != nil {
		t.Fatalf("NewIndex failed: %v", err)
	}

	ids := []uint64{101, 102, 103, 104}
	// 8-dim synthetic unit-like vectors:
	// 101 (q.macil) & 102 (g.aith) both align on axis 0 (sword concept)
	// 103 (q.silme) aligns on axis 1 (starlight concept)
	// 104 (phonetic-rule) aligns on axis 0 (should be filtered out by default)
	raw := []float32{
		0.98, 0.05, 0, 0, 0, 0, 0, 0, // 101 q.macil
		0.99, 0.01, 0, 0, 0, 0, 0, 0, // 102 g.aith (slightly higher raw cosine, lower era)
		0.05, 0.99, 0, 0, 0, 0, 0, 0, // 103 q.silme
		1.00, 0.00, 0, 0, 0, 0, 0, 0, // 104 aq.sr-rule (non-lexical)
	}
	meta := VectorMeta{
		EldamoVersion:  "0.8.14",
		DatasetSHA256:  "abc123",
		EmbeddingModel: "gemini-embedding-2",
	}

	var buf bytes.Buffer
	if err := WriteVectorIndexGzip(&buf, meta, QuantInt8, 8, ids, raw); err != nil {
		t.Fatalf("WriteVectorIndexGzip(int8) error: %v", err)
	}

	vi, err := LoadVectorIndexGzip(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("LoadVectorIndexGzip error: %v", err)
	}
	if vi.Count() != 4 || vi.Dims != 8 || vi.Quant != QuantInt8 {
		t.Fatalf("loaded VectorIndex = count:%d dims:%d quant:%d", vi.Count(), vi.Dims, vi.Quant)
	}

	// ValidateAgainst accepts canonical family alias (gemini-embedding-2 <-> gemini-embedding-2-preview)
	// and rejects version/model/dim mismatches.
	if err := vi.ValidateAgainst("0.8.14", "gemini-embedding-2-preview", 8); err != nil {
		t.Errorf("ValidateAgainst(compatible preview alias) failed: %v", err)
	}
	if err := vi.ValidateAgainst("0.8.15", "gemini-embedding-2-preview", 8); err == nil {
		t.Error("expected version mismatch error")
	}
	if err := vi.ValidateAgainst("0.8.14", "gemini-embedding-001", 8); err == nil {
		t.Error("expected orthogonal model family error")
	}
	if err := vi.ValidateAgainst("0.8.14", "gemini-embedding-2", 768); err == nil {
		t.Error("expected dim mismatch error")
	}

	// Pure semantic search on axis 0: excludes phonetic-rule (104) by default,
	// and gentle era-tier boost lifts Late Quenya q.macil (101) above Gnomish g.aith (102).
	qAxis0 := []float32{1, 0, 0, 0, 0, 0, 0, 0}
	semHits, err := idx.SemanticSearch(vi, "", qAxis0, VectorSearchOptions{Hybrid: false, Limit: 5})
	if err != nil {
		t.Fatalf("SemanticSearch error: %v", err)
	}
	if len(semHits) != 3 {
		t.Fatalf("expected 3 lexical hits (excluding phonetic-rule 104), got %d", len(semHits))
	}
	if semHits[0].Word.ID != "101" {
		t.Errorf("top semantic hit = %s (%s.%s), want 101 (q.macil via era boost)", semHits[0].Word.ID, semHits[0].Word.Language, semHits[0].Word.Word)
	}
	if math.Abs(float64(semHits[0].Similarity-1.0)) > 0.05 {
		t.Errorf("q.macil similarity = %v, want ~1.0", semHits[0].Similarity)
	}

	// Explicitly requesting speech="phonetic-rule" includes 104.
	ruleHits, err := idx.SemanticSearch(vi, "", qAxis0, VectorSearchOptions{Speech: "phonetic-rule", Limit: 5})
	if err != nil || len(ruleHits) != 1 || ruleHits[0].Word.ID != "104" {
		t.Errorf("explicit phonetic-rule search = %+v (err=%v), want [104]", ruleHits, err)
	}

	// Hybrid RRF mode fuses keyword + semantic cleanly.
	hybHits, err := idx.SemanticSearch(vi, "sword", qAxis0, VectorSearchOptions{Hybrid: true, Limit: 5})
	if err != nil || len(hybHits) == 0 || hybHits[0].Word.ID != "101" {
		t.Errorf("hybrid RRF search = %+v (err=%v), want 101 (q.macil) first", hybHits, err)
	}
}
