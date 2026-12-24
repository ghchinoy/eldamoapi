package main

import (
	"testing"

	"github.com/ghchinoy/eldamoapi/data"
	"github.com/ghchinoy/eldamoapi/index"
)

func TestSearchForWords(t *testing.T) {
	rawBytes, err := data.GetJSONL()
	if err != nil {
		t.Fatalf("Failed to decompress: %v", err)
	}
	idx, err := index.NewIndex(rawBytes)
	if err != nil {
		t.Fatalf("Failed to init: %v", err)
	}

	targets := []string{"shaft", "spear", "arrow", "rod", "stem", "pole"}
	for _, target := range targets {
		matches := idx.SearchKeyword(target, "", "", "")
		if len(matches) == 0 {
			t.Errorf("expected non-zero keyword search matches for %q", target)
		}
	}
}
