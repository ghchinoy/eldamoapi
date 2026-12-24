package index

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
)

// BundleDiff captures structural and content changes between two Eldamo lexicon
// bundles so dataset upgrades can be audited and regression-checked before release.
type BundleDiff struct {
	OldWordCount    int
	NewWordCount    int
	WordCountDelta  int
	AddedIDs        []string
	RemovedIDs      []string
	ModifiedWordIDs []string
	LanguageDeltas  map[string]int
	OldDerivEdges   int
	NewDerivEdges   int
	DerivEdgeDelta  int
}

// CompareBundles diffs two loaded lexicon indexes and returns deterministic,
// sorted ID lists and aggregate count deltas.
func CompareBundles(oldIdx, newIdx *Index) *BundleDiff {
	diff := &BundleDiff{
		OldWordCount:   len(oldIdx.Words),
		NewWordCount:   len(newIdx.Words),
		WordCountDelta: len(newIdx.Words) - len(oldIdx.Words),
		LanguageDeltas: make(map[string]int),
		OldDerivEdges:  countEdges(oldIdx.DerivsSource),
		NewDerivEdges:  countEdges(newIdx.DerivsSource),
	}
	diff.DerivEdgeDelta = diff.NewDerivEdges - diff.OldDerivEdges

	for id, oldW := range oldIdx.Words {
		diff.LanguageDeltas[oldW.Language]--
		newW, exists := newIdx.Words[id]
		if !exists {
			diff.RemovedIDs = append(diff.RemovedIDs, id)
			continue
		}
		if !wordsEqual(oldW, newW) {
			diff.ModifiedWordIDs = append(diff.ModifiedWordIDs, id)
		}
	}

	for id, newW := range newIdx.Words {
		diff.LanguageDeltas[newW.Language]++
		if _, exists := oldIdx.Words[id]; !exists {
			diff.AddedIDs = append(diff.AddedIDs, id)
		}
	}

	for lang, delta := range diff.LanguageDeltas {
		if delta == 0 {
			delete(diff.LanguageDeltas, lang)
		}
	}

	sort.Strings(diff.AddedIDs)
	sort.Strings(diff.RemovedIDs)
	sort.Strings(diff.ModifiedWordIDs)
	return diff
}

// ValidateUpgrade enforces basic safety bounds on a bundle upgrade:
//   - removal ratio (len(RemovedIDs) / OldWordCount) must not exceed maxRemovalRatio
//   - every ID in requiredIDs must still be present (not removed)
func (d *BundleDiff) ValidateUpgrade(maxRemovalRatio float64, requiredIDs []string) error {
	if d.NewWordCount == 0 {
		return fmt.Errorf("new bundle is empty (0 words)")
	}
	if d.OldWordCount > 0 && maxRemovalRatio >= 0 {
		ratio := float64(len(d.RemovedIDs)) / float64(d.OldWordCount)
		if ratio > maxRemovalRatio {
			return fmt.Errorf("bundle removal ratio %.4f (%d/%d words removed) exceeds limit %.4f",
				ratio, len(d.RemovedIDs), d.OldWordCount, maxRemovalRatio)
		}
	}

	removedSet := make(map[string]struct{}, len(d.RemovedIDs))
	for _, id := range d.RemovedIDs {
		removedSet[id] = struct{}{}
	}
	var missing []string
	for _, id := range requiredIDs {
		if _, removed := removedSet[id]; removed {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("required golden word IDs removed in new bundle: %s", strings.Join(missing, ", "))
	}
	return nil
}

// Summary formats a concise human-readable report of the bundle diff.
func (d *BundleDiff) Summary() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Words: %d -> %d (%+d) | Added: %d | Removed: %d | Modified: %d | Deriv edges: %d -> %d (%+d)",
		d.OldWordCount, d.NewWordCount, d.WordCountDelta,
		len(d.AddedIDs), len(d.RemovedIDs), len(d.ModifiedWordIDs),
		d.OldDerivEdges, d.NewDerivEdges, d.DerivEdgeDelta,
	)

	if len(d.LanguageDeltas) > 0 {
		langs := make([]string, 0, len(d.LanguageDeltas))
		for lang := range d.LanguageDeltas {
			langs = append(langs, lang)
		}
		sort.Strings(langs)
		parts := make([]string, 0, len(langs))
		for _, lang := range langs {
			parts = append(parts, fmt.Sprintf("%s:%+d", lang, d.LanguageDeltas[lang]))
		}
		fmt.Fprintf(&b, "\nLanguage deltas: %s", strings.Join(parts, ", "))
	}
	return b.String()
}

// LoadBundleFile loads an Eldamo JSONL or gzipped JSONL (.gz) bundle from disk
// and builds an Index for cross-version comparison.
func LoadBundleFile(path string) (*Index, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("opening bundle %q: %w", path, err)
	}
	defer func() { _ = f.Close() }()

	var r io.Reader = f
	if strings.HasSuffix(strings.ToLower(path), ".gz") {
		gz, err := gzip.NewReader(f)
		if err != nil {
			return nil, fmt.Errorf("decompressing bundle %q: %w", path, err)
		}
		defer func() { _ = gz.Close() }()
		r = gz
	}

	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("reading bundle %q: %w", path, err)
	}
	return NewIndex(raw)
}

func countEdges(adj map[string][]string) int {
	total := 0
	for _, targets := range adj {
		total += len(targets)
	}
	return total
}

func wordsEqual(a, b *FlatWord) bool {
	return a.Word == b.Word &&
		a.Language == b.Language &&
		a.Speech == b.Speech &&
		a.Gloss == b.Gloss &&
		a.NGloss == b.NGloss &&
		a.Category == b.Category &&
		a.NotesCleaned == b.NotesCleaned &&
		slices.Equal(a.Derivs, b.Derivs) &&
		slices.Equal(a.Precursors, b.Precursors)
}
