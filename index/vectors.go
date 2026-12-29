package index

import (
	"bytes"
	"compress/gzip"
	"container/heap"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ELDV v1 binary vector sidecar constants (see docs/vector-search-spike.md §3).
const (
	VectorFormatMagic   = "ELDV"
	VectorFormatVersion = 1

	QuantFloat32 uint8 = 0
	QuantFloat16 uint8 = 1
	QuantInt8    uint8 = 2

	defaultSemanticLimit = 10
	maxSemanticLimit     = 30
	rrfConstantK         = 60.0
)

// VectorMeta stores provenance metadata inside the ELDV v1 header so startup
// can fail fast if a vector sidecar does not match the embedded lexicon bundle
// or configured embedding model space.
type VectorMeta struct {
	EldamoVersion        string `json:"eldamo_version"`
	DatasetSHA256        string `json:"dataset_sha256,omitempty"`
	EmbeddingModel       string `json:"embedding_model"`
	OutputDimensionality int    `json:"output_dimensionality"`
}

// VectorIndex holds an in-memory, pure-Go (CGO_ENABLED=0) unit-normalized
// vector matrix keyed by Eldamo page-ID.
type VectorIndex struct {
	Meta   VectorMeta
	Quant  uint8
	Dims   int
	IDs    []uint64
	IDStrs []string
	idPos  map[string]int

	f32    []float32 // populated when Quant == QuantFloat32
	i8     []int8    // populated when Quant == QuantInt8
	scales []float32 // per-vector symmetric scale (maxAbs / 127.0) when Quant == QuantInt8
}

// CanonicalEmbeddingFamily normalizes equivalent model aliases into a single
// vector-space family identifier (e.g. "gemini-embedding-2" and
// "gemini-embedding-2-preview" share the same vector space, whereas
// "gemini-embedding-001" is orthogonal).
func CanonicalEmbeddingFamily(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	m = strings.TrimPrefix(m, "models/")
	if idx := strings.LastIndex(m, "/"); idx >= 0 {
		m = m[idx+1:]
	}
	switch m {
	case "gemini-embedding-2", "gemini-embedding-2-preview":
		return "gemini-embedding-2"
	default:
		return m
	}
}

// Count returns the number of indexed word vectors.
func (vi *VectorIndex) Count() int {
	if vi == nil {
		return 0
	}
	return len(vi.IDs)
}

// ValidateAgainst verifies that vi matches the expected Eldamo dataset version,
// embedding model family, and vector dimensionality.
func (vi *VectorIndex) ValidateAgainst(wantEldamoVersion, wantEmbeddingModel string, wantDims int) error {
	if vi == nil {
		return fmt.Errorf("vector index is nil")
	}
	if wantEldamoVersion != "" && vi.Meta.EldamoVersion != "" && vi.Meta.EldamoVersion != wantEldamoVersion {
		return fmt.Errorf("vector sidecar eldamo_version=%q does not match embedded bundle version %q",
			vi.Meta.EldamoVersion, wantEldamoVersion)
	}
	if wantEmbeddingModel != "" && vi.Meta.EmbeddingModel != "" {
		gotFam := CanonicalEmbeddingFamily(vi.Meta.EmbeddingModel)
		wantFam := CanonicalEmbeddingFamily(wantEmbeddingModel)
		if gotFam != wantFam {
			return fmt.Errorf("vector sidecar embedding_model=%q (family %q) is incompatible with configured model %q (family %q)",
				vi.Meta.EmbeddingModel, gotFam, wantEmbeddingModel, wantFam)
		}
	}
	if wantDims > 0 && vi.Dims != wantDims {
		return fmt.Errorf("vector sidecar dims=%d does not match expected dims=%d", vi.Dims, wantDims)
	}
	return nil
}

// WriteVectorIndexGzip encodes ids and raw float32 vectors (length len(ids)*dims)
// into a deterministic gzipped ELDV v1 stream. Each vector is L2-normalized
// before serialization (and symmetrically quantized when quant == QuantInt8).
func WriteVectorIndexGzip(w io.Writer, meta VectorMeta, quant uint8, dims int, ids []uint64, rawF32 []float32) error {
	if dims <= 0 || dims > math.MaxUint16 {
		return fmt.Errorf("invalid dims %d", dims)
	}
	if quant != QuantFloat32 && quant != QuantInt8 {
		return fmt.Errorf("unsupported quantization mode %d (expected float32=0 or int8=2)", quant)
	}
	if len(rawF32) != len(ids)*dims {
		return fmt.Errorf("raw vector length %d does not match count(%d)*dims(%d)", len(rawF32), len(ids), dims)
	}
	if meta.OutputDimensionality == 0 {
		meta.OutputDimensionality = dims
	}

	metaBytes, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("marshal vector metadata: %w", err)
	}
	if len(metaBytes) > math.MaxUint16 {
		return fmt.Errorf("vector metadata too large (%d bytes)", len(metaBytes))
	}

	var buf bytes.Buffer
	buf.WriteString(VectorFormatMagic)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(VectorFormatVersion))
	buf.WriteByte(quant)
	buf.WriteByte(0)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(dims))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(ids)))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(len(metaBytes)))
	buf.Write(metaBytes)

	for _, id := range ids {
		_ = binary.Write(&buf, binary.LittleEndian, id)
	}

	n := len(ids)
	switch quant {
	case QuantFloat32:
		for i := range n {
			norm := l2Normalize(rawF32[i*dims : (i+1)*dims])
			for _, x := range norm {
				_ = binary.Write(&buf, binary.LittleEndian, math.Float32bits(x))
			}
		}
	case QuantInt8:
		scales := make([]float32, n)
		payload := make([]byte, n*dims)
		for i := range n {
			norm := l2Normalize(rawF32[i*dims : (i+1)*dims])
			q, sc := quantizeInt8(norm)
			scales[i] = sc
			base := i * dims
			for j, v := range q {
				payload[base+j] = byte(v)
			}
		}
		for _, sc := range scales {
			_ = binary.Write(&buf, binary.LittleEndian, math.Float32bits(sc))
		}
		buf.Write(payload)
	}

	gw, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return fmt.Errorf("create gzip writer: %w", err)
	}
	gw.ModTime = time.Time{} // deterministic output
	if _, err := gw.Write(buf.Bytes()); err != nil {
		_ = gw.Close()
		return fmt.Errorf("write gzip stream: %w", err)
	}
	if err := gw.Close(); err != nil {
		return fmt.Errorf("close gzip stream: %w", err)
	}
	return nil
}

// LoadVectorIndexFile reads and decodes a gzipped ELDV v1 file from path.
func LoadVectorIndexFile(path string) (*VectorIndex, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open vector sidecar %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	return LoadVectorIndexGzip(f)
}

// LoadVectorIndexGzip decompresses and decodes an ELDV v1 binary vector stream.
func LoadVectorIndexGzip(r io.Reader) (*VectorIndex, error) {
	gr, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("open gzip stream: %w", err)
	}
	defer func() { _ = gr.Close() }()

	raw, err := io.ReadAll(gr)
	if err != nil {
		return nil, fmt.Errorf("decompress vector sidecar: %w", err)
	}
	if len(raw) < 16 {
		return nil, fmt.Errorf("vector sidecar truncated (%d bytes)", len(raw))
	}
	if string(raw[:4]) != VectorFormatMagic {
		return nil, fmt.Errorf("invalid vector sidecar magic %q (expected %q)", string(raw[:4]), VectorFormatMagic)
	}
	version := binary.LittleEndian.Uint16(raw[4:6])
	if version != VectorFormatVersion {
		return nil, fmt.Errorf("unsupported vector sidecar version %d (expected %d)", version, VectorFormatVersion)
	}
	quant := raw[6]
	dims := int(binary.LittleEndian.Uint16(raw[8:10]))
	count := int(binary.LittleEndian.Uint32(raw[10:14]))
	metaLen := int(binary.LittleEndian.Uint16(raw[14:16]))

	if dims <= 0 {
		return nil, fmt.Errorf("invalid vector sidecar dims=%d", dims)
	}
	off := 16
	if len(raw) < off+metaLen {
		return nil, fmt.Errorf("vector sidecar metadata truncated")
	}
	var meta VectorMeta
	if metaLen > 0 {
		if err := json.Unmarshal(raw[off:off+metaLen], &meta); err != nil {
			return nil, fmt.Errorf("decode vector sidecar metadata: %w", err)
		}
	}
	off += metaLen

	idsBytes := count * 8
	if len(raw) < off+idsBytes {
		return nil, fmt.Errorf("vector sidecar page IDs truncated")
	}

	vi := &VectorIndex{
		Meta:   meta,
		Quant:  quant,
		Dims:   dims,
		IDs:    make([]uint64, count),
		IDStrs: make([]string, count),
		idPos:  make(map[string]int, count),
	}
	for i := range count {
		id := binary.LittleEndian.Uint64(raw[off : off+8])
		idStr := strconv.FormatUint(id, 10)
		vi.IDs[i] = id
		vi.IDStrs[i] = idStr
		vi.idPos[idStr] = i
		off += 8
	}

	switch quant {
	case QuantFloat32:
		need := count * dims * 4
		if len(raw) < off+need {
			return nil, fmt.Errorf("vector sidecar float32 payload truncated")
		}
		vi.f32 = make([]float32, count*dims)
		for i := range count * dims {
			vi.f32[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[off : off+4]))
			off += 4
		}
	case QuantInt8:
		need := count*4 + count*dims
		if len(raw) < off+need {
			return nil, fmt.Errorf("vector sidecar int8 payload truncated")
		}
		vi.scales = make([]float32, count)
		for i := range count {
			vi.scales[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[off : off+4]))
			off += 4
		}
		vi.i8 = make([]int8, count*dims)
		for i := range count * dims {
			vi.i8[i] = int8(raw[off+i])
		}
	default:
		return nil, fmt.Errorf("unsupported vector sidecar quant=%d", quant)
	}

	return vi, nil
}

// ── Math kernels (pure Go, 4x-unrolled, zero dependencies) ───────────────────

func l2Normalize(v []float32) []float32 {
	out := make([]float32, len(v))
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return out
	}
	inv := float32(1.0 / math.Sqrt(sum))
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}

func quantizeInt8(v []float32) ([]int8, float32) {
	var maxAbs float32
	for _, x := range v {
		if a := float32(math.Abs(float64(x))); a > maxAbs {
			maxAbs = a
		}
	}
	if maxAbs == 0 {
		return make([]int8, len(v)), 1
	}
	scale := maxAbs / 127.0
	inv := 127.0 / maxAbs
	q := make([]int8, len(v))
	for i, x := range v {
		val := int32(math.Round(float64(x * inv)))
		if val > 127 {
			val = 127
		} else if val < -127 {
			val = -127
		}
		q[i] = int8(val)
	}
	return q, scale
}

func dotF32Unrolled(a, b []float32) float32 {
	var s0, s1, s2, s3 float32
	n := len(a)
	i := 0
	for ; i <= n-4; i += 4 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		sum += a[i] * b[i]
	}
	return sum
}

func dotInt8Unrolled(q, v []int8) int32 {
	var s0, s1, s2, s3 int32
	n := len(q)
	i := 0
	for ; i <= n-4; i += 4 {
		s0 += int32(q[i]) * int32(v[i])
		s1 += int32(q[i+1]) * int32(v[i+1])
		s2 += int32(q[i+2]) * int32(v[i+2])
		s3 += int32(q[i+3]) * int32(v[i+3])
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		sum += int32(q[i]) * int32(v[i])
	}
	return sum
}

func (vi *VectorIndex) similarityAt(pos int, qNorm []float32, qi8 []int8, qScale float32) float32 {
	d := vi.Dims
	if vi.Quant == QuantInt8 {
		dot := dotInt8Unrolled(qi8, vi.i8[pos*d:(pos+1)*d])
		return float32(dot) * qScale * vi.scales[pos]
	}
	return dotF32Unrolled(qNorm, vi.f32[pos*d:(pos+1)*d])
}

// ── Top-K min-heap ───────────────────────────────────────────────────────────

type vecCandidate struct {
	pos int
	sim float32
}

type vecMinHeap []vecCandidate

func (h vecMinHeap) Len() int           { return len(h) }
func (h vecMinHeap) Less(i, j int) bool { return h[i].sim < h[j].sim }
func (h vecMinHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *vecMinHeap) Push(x any)        { *h = append(*h, x.(vecCandidate)) }
func (h *vecMinHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}

func isNonLexicalSpeech(speech string) bool {
	switch strings.ToLower(strings.TrimSpace(speech)) {
	case "phonetic-rule", "phoneme", "phonetic-group", "phonetics", "grammar":
		return true
	default:
		return false
	}
}

func isEmptyOrUnglossed(s string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(s))
	return trimmed == "" || trimmed == "[unglossed]" || trimmed == "unglossed"
}

// isUnglossedWord reports whether w lacks both an attested gloss and an ngloss.
// Multilingual embedding models can mis-embed unglossed Elvish forms using real-world
// homographs (e.g., Q. finca² matching Spanish "finca" for "farm"), so semantic
// search excludes them by default while exact enquire_lexicon keeps them findable.
func isUnglossedWord(w *FlatWord) bool {
	return isEmptyOrUnglossed(w.Gloss) && isEmptyOrUnglossed(w.NGloss)
}

// VectorSearchOptions configures semantic and RRF hybrid lexicon retrieval.
type VectorSearchOptions struct {
	Languages         []string // Optional resolved language codes
	Speech            string   // Optional resolved part-of-speech code
	Category          string   // Optional normalized category code
	IncludeNonLexical bool     // When false (default), excludes grammar/phonetic-rule/phoneme entries unless Speech selects one
	IncludeUnglossed  bool     // When false (default), excludes [unglossed] entries lacking gloss/ngloss
	Hybrid            bool     // Fuse deterministic keyword matches with semantic similarity via RRF (k=60)
	Limit             int      // Max results to return (default 10, max 30)
}

// VectorSearchMatch pairs a matched FlatWord with its cosine similarity and
// final ranking score (incorporating RRF hybrid fusion and gentle era-tier boost).
type VectorSearchMatch struct {
	Word       *FlatWord
	Similarity float32
	Score      float64
}

// SemanticSearch executes an exact pure-Go vector similarity scan over vi
// (optionally fused with deterministic keyword/Trie matches via RRF k=60) and
// applies a gentle era-tier tiebreaker so canonical Late Quenya/Sindarin/Primitive
// entries outrank Early/Gnomish drafts on equivalent concepts.
func (idx *Index) SemanticSearch(vi *VectorIndex, query string, queryVec []float32, opts VectorSearchOptions) ([]VectorSearchMatch, error) {
	if vi == nil || vi.Count() == 0 {
		return nil, fmt.Errorf("vector index is not loaded")
	}
	if len(queryVec) != vi.Dims {
		return nil, fmt.Errorf("query vector has %d dimensions, want %d", len(queryVec), vi.Dims)
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = defaultSemanticLimit
	}
	if limit > maxSemanticLimit {
		limit = maxSemanticLimit
	}

	langSet := make(map[string]bool, len(opts.Languages))
	for _, l := range opts.Languages {
		if l != "" {
			langSet[strings.ToLower(l)] = true
		}
	}
	resolvedSpeech := idx.ResolveSpeech(opts.Speech)
	resolvedCat := NormalizeCategory(opts.Category)
	allowNonLexical := opts.IncludeNonLexical || isNonLexicalSpeech(resolvedSpeech)

	matchesFilters := func(w *FlatWord) bool {
		if w == nil {
			return false
		}
		if !allowNonLexical && isNonLexicalSpeech(w.Speech) {
			return false
		}
		if !opts.IncludeUnglossed && isUnglossedWord(w) {
			return false
		}
		if len(langSet) > 0 && !langSet[strings.ToLower(w.Language)] {
			return false
		}
		if resolvedSpeech != "" && !strings.EqualFold(w.Speech, resolvedSpeech) {
			return false
		}
		if resolvedCat != "" && !strings.EqualFold(w.Category, resolvedCat) {
			return false
		}
		return true
	}

	qNorm := l2Normalize(queryVec)
	var qi8 []int8
	var qScale float32
	if vi.Quant == QuantInt8 {
		qi8, qScale = quantizeInt8(qNorm)
	}

	n := vi.Count()
	sims := make([]float32, n)
	eligible := make([]bool, n)

	scanRange := func(start, end int) {
		for i := start; i < end; i++ {
			w := idx.Words[vi.IDStrs[i]]
			if !matchesFilters(w) {
				continue
			}
			eligible[i] = true
			sims[i] = vi.similarityAt(i, qNorm, qi8, qScale)
		}
	}

	workers := 1
	if n >= 4096 {
		workers = min(runtime.NumCPU(), 8)
	}
	if workers <= 1 {
		scanRange(0, n)
	} else {
		var wg sync.WaitGroup
		chunk := (n + workers - 1) / workers
		for w := range workers {
			s := w * chunk
			e := min(s+chunk, n)
			if s >= e {
				break
			}
			wg.Add(1)
			go func(start, end int) {
				defer wg.Done()
				scanRange(start, end)
			}(s, e)
		}
		wg.Wait()
	}

	// Collect top candidate pool via bounded min-heap.
	poolK := max(limit*4, 60)
	h := make(vecMinHeap, 0, poolK+1)
	for i := range n {
		if !eligible[i] {
			continue
		}
		sc := sims[i]
		if len(h) < poolK {
			heap.Push(&h, vecCandidate{pos: i, sim: sc})
		} else if sc > h[0].sim {
			h[0] = vecCandidate{pos: i, sim: sc}
			heap.Fix(&h, 0)
		}
	}
	sort.Slice(h, func(i, j int) bool { return h[i].sim > h[j].sim })

	// Pure semantic mode: cosine similarity + gentle era-tier boost (up to +0.04 for q/s/p).
	if !opts.Hybrid || strings.TrimSpace(query) == "" {
		out := make([]VectorSearchMatch, 0, len(h))
		for _, c := range h {
			w := idx.Words[vi.IDStrs[c.pos]]
			eraBoost := float64(languageEraScore(w.Language)) / 1000.0 // +0.040 for q/s/p, +0.030 nq/ns, +0.005 eq/g
			out = append(out, VectorSearchMatch{
				Word:       w,
				Similarity: c.sim,
				Score:      float64(c.sim) + eraBoost,
			})
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].Score != out[j].Score {
				return out[i].Score > out[j].Score
			}
			if out[i].Similarity != out[j].Similarity {
				return out[i].Similarity > out[j].Similarity
			}
			return out[i].Word.ID < out[j].Word.ID
		})
		if len(out) > limit {
			out = out[:limit]
		}
		return out, nil
	}

	// RRF Hybrid mode (k=60): fuse top-pool semantic hits with top-50 deterministic
	// keyword/Trie hits, plus a gentle era-tier tiebreaker (up to +0.0012).
	type fusedEntry struct {
		word  *FlatWord
		sim   float32
		score float64
	}
	fused := make(map[string]*fusedEntry, len(h)+32)

	for rank, c := range h {
		idStr := vi.IDStrs[c.pos]
		w := idx.Words[idStr]
		fused[idStr] = &fusedEntry{
			word:  w,
			sim:   c.sim,
			score: 1.0 / (rrfConstantK + float64(rank+1)),
		}
	}

	kwMatches, _ := idx.SearchWithOptions(query, SearchOptions{
		Languages: opts.Languages,
		Speech:    resolvedSpeech,
		Category:  resolvedCat,
		SearchIn:  "all",
	})
	kwRank := 0
	for _, m := range kwMatches {
		if kwRank >= 50 {
			break
		}
		if !matchesFilters(m.Word) {
			continue
		}
		kwRank++
		fe, ok := fused[m.Word.ID]
		if !ok {
			var sim float32
			if pos, found := vi.idPos[m.Word.ID]; found {
				sim = vi.similarityAt(pos, qNorm, qi8, qScale)
			}
			fe = &fusedEntry{word: m.Word, sim: sim}
			fused[m.Word.ID] = fe
		}
		fe.score += 1.0 / (rrfConstantK + float64(kwRank))
	}

	out := make([]VectorSearchMatch, 0, len(fused))
	for _, fe := range fused {
		eraTiebreak := float64(languageEraScore(fe.word.Language)) * 0.00003 // up to +0.0012
		out = append(out, VectorSearchMatch{
			Word:       fe.word,
			Similarity: fe.sim,
			Score:      fe.score + eraTiebreak,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		if out[i].Similarity != out[j].Similarity {
			return out[i].Similarity > out[j].Similarity
		}
		return out[i].Word.ID < out[j].Word.ID
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
