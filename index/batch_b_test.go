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

	// 4. Precision & recall regression checks (eldamo-server-k12.10):
	//    a) from="zm" must match AQ [z] assimilated to [m], [n] (10156157) and must NOT
	//       false-positive on Adûnaic 4246860051 whose class is "{bdglrzmŋ}₁ɣ".
	zmRules, _, err := idx.SearchPhoneticRules(index.PhoneticRuleOptions{From: "zm"})
	if err != nil || len(zmRules) == 0 {
		t.Fatalf("SearchPhoneticRules(from=zm) got %d rules (err=%v)", len(zmRules), err)
	}
	foundAQZM := false
	for _, r := range zmRules {
		if r.Word.ID == "10156157" {
			foundAQZM = true
		}
		if r.Word.ID == "4246860051" {
			t.Errorf("from='zm' false-positived on Adûnaic class {bdglrzmŋ}₁ɣ (4246860051)")
		}
	}
	if !foundAQZM {
		t.Errorf("from='zm' missed AQ rule 10156157")
	}

	//    b) from="sr" in q,aq matches primary [sr] became [ss] (1606156545) AND surfaces
	//       multi-stage [z] and [ð] assimilated to following [r], [l] (1472480589, sr > zr > rr).
	srMulti, _, err := idx.SearchPhoneticRules(index.PhoneticRuleOptions{
		From:      "sr",
		Languages: []string{"q", "aq"},
	})
	if err != nil || len(srMulti) < 2 {
		t.Fatalf("SearchPhoneticRules(from=sr, q,aq) got %d rules (err=%v)", len(srMulti), err)
	}
	if srMulti[0].Word.ID != "1606156545" {
		t.Errorf("from='sr' top rule = %s (%s), want 1606156545 ([sr] became [ss])", srMulti[0].Word.ID, srMulti[0].Word.Word)
	}
	foundStage2 := false
	for _, r := range srMulti {
		if r.Word.ID == "1472480589" {
			foundStage2 = true
		}
	}
	if !foundStage2 {
		t.Errorf("from='sr' missed multi-stage rule 1472480589 ([z] and [ð] assimilated to [r], [l])")
	}

	//    c) Class expansion lets concrete member from="zr" match "{zð}r|{zð}l" (1472480589).
	zrRules, _, err := idx.SearchPhoneticRules(index.PhoneticRuleOptions{
		From:      "zr",
		Languages: []string{"q", "aq"},
	})
	if err != nil || len(zrRules) == 0 || zrRules[0].Word.ID != "1472480589" {
		t.Errorf("from='zr' expected 1472480589 first via {zð}r class expansion, got %+v (err=%v)", zrRules, err)
	}

	// 5. Invalid context rejected cleanly
	if _, _, err := idx.SearchPhoneticRules(index.PhoneticRuleOptions{Context: "bogus"}); err == nil {
		t.Error("expected error for invalid context")
	}
}
