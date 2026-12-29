package index_test

import (
	"strings"
	"testing"

	"github.com/ghchinoy/eldamoapi/index"
)

func TestEmbeddedBundle_GetCognatesCanonicalPairs(t *testing.T) {
	_, idx := loadEmbeddedBundle(t)

	// All 6 real session examples from eldamo-server-k12.3:
	// Q. cirya¹ <-> S. cair, Q. resta <-> S. rîdh, Q. yávë <-> S. iavas,
	// Q. már <-> S. bâr, Q. -sta¹ <-> S. -ath, Q. lanta- <-> S. danna-
	pairs := []struct {
		srcID   string
		srcName string
		wantID  string
		wantLbl string
	}{
		{"2977430193", "Q. cirya¹", "1507132685", "S. cair"},
		{"3409017825", "Q. resta", "2881064821", "S. rîdh"},
		{"676043631", "Q. yávë", "381807465", "S. iavas"},
		{"1556996255", "Q. már", "1964807933", "S. bâr"},
		{"3478821551", "Q. -sta¹", "2414137689", "S. -ath"},
		{"3089681113", "Q. lanta-", "1145289087", "S. danna-"},
	}

	for _, tc := range pairs {
		lookup, ok := idx.GetCognates(tc.srcID, nil, 10)
		if !ok {
			t.Fatalf("GetCognates(%s %s) returned found=false", tc.srcName, tc.srcID)
		}
		if len(lookup.SharedAncestors) == 0 {
			t.Errorf("GetCognates(%s) returned 0 shared ancestors", tc.srcName)
		}
		found := false
		for _, g := range lookup.Groups {
			for _, w := range g.Entries {
				if w.ID == tc.wantID {
					found = true
					break
				}
			}
		}
		if !found {
			t.Errorf("GetCognates(%s %s) missed expected cognate %s (%s); groups=%d total=%d",
				tc.srcName, tc.srcID, tc.wantLbl, tc.wantID, len(lookup.Groups), lookup.Total)
		}
	}
}

func TestEmbeddedBundle_SearchPhoneticRules(t *testing.T) {
	_, idx := loadEmbeddedBundle(t)

	// 1. sr -> ss in Ancient Quenya (id=1606156545)
	srRules, total, err := idx.SearchPhoneticRules(index.PhoneticRuleOptions{
		From: "sr",
		To:   "ss",
	})
	if err != nil {
		t.Fatalf("SearchPhoneticRules(sr->ss) error: %v", err)
	}
	if total == 0 || srRules[0].Word.ID != "1606156545" {
		t.Errorf("SearchPhoneticRules(sr->ss) = total:%d top:%+v, want aq [sr] became [ss] (1606156545)", total, srRules)
	}

	// 2. nm -> nw in Quenya/Sindarin
	nmRules, _, err := idx.SearchPhoneticRules(index.PhoneticRuleOptions{
		From:      "nm",
		To:        "nw",
		Languages: []string{"q", "s"},
	})
	if err != nil || len(nmRules) < 2 {
		t.Errorf("SearchPhoneticRules(nm->nw, q/s) got %d rules (err=%v), want >= 2", len(nmRules), err)
	}

	// 3. Context="cluster" + query="shorten" returns cluster vowel-shortening rules
	clRules, _, err := idx.SearchPhoneticRules(index.PhoneticRuleOptions{
		Context: "cluster",
		Query:   "shortened",
	})
	if err != nil || len(clRules) == 0 {
		t.Fatalf("SearchPhoneticRules(cluster, shortened) got %d rules (err=%v)", len(clRules), err)
	}
	for _, r := range clRules {
		if !strings.EqualFold(r.Word.Speech, "phonetic-rule") {
			t.Errorf("unexpected non-rule entry %s (%s)", r.Word.ID, r.Word.Speech)
		}
	}

	// 4. Invalid context rejected cleanly
	if _, _, err := idx.SearchPhoneticRules(index.PhoneticRuleOptions{Context: "bogus"}); err == nil {
		t.Error("expected error for invalid context")
	}
}
