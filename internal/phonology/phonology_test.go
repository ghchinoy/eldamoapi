package phonology

import (
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/ghchinoy/eldamoapi/data"
	"github.com/ghchinoy/eldamoapi/index"
)

var (
	testIdxOnce sync.Once
	testIdx     *index.Index
	testIdxErr  error
)

func loadTestIndex(t *testing.T) *index.Index {
	t.Helper()
	testIdxOnce.Do(func() {
		raw, err := data.GetJSONL()
		if err != nil {
			testIdxErr = err
			return
		}
		testIdx, testIdxErr = index.NewIndex(raw)
	})
	if testIdxErr != nil {
		t.Fatalf("failed to load test Eldamo index: %v", testIdxErr)
	}
	return testIdx
}

func syllableTexts(syls []Syllable) []string {
	out := make([]string, len(syls))
	for i, s := range syls {
		out[i] = s.Text
	}
	return out
}

func hasFindingCode(findings []Finding, code string) bool {
	for _, f := range findings {
		if f.Code == code {
			return true
		}
	}
	return false
}

// TestArdaOracleCanonicalCorpus verifies 100% parity with eldamo-app/internal/prosody
// against the 40-word canonical corpus cross-validated with Digital Tolkien's `arda` oracle.
func TestArdaOracleCanonicalCorpus(t *testing.T) {
	corpus := []struct {
		word       string
		lang       string
		wantCount  int
		wantStress int
	}{
		{"Isildur", "q", 3, 1},
		{"Aulë", "q", 2, 0},
		{"Eärendil", "q", 4, 2},
		{"Eressëa", "q", 4, 1},
		{"Elrond", "s", 2, 0},
		{"Aragorn", "s", 3, 0},
		{"Tinúviel", "s", 4, 1},
		{"Thingol", "s", 2, 0},
		{"Foalókë", "q", 4, 2},
		{"Ringló", "s", 2, 0},
		{"Angband", "s", 2, 0},
		{"Angmar", "s", 2, 0},
		{"Glorfindel", "s", 3, 1},
		{"Glaurung", "s", 2, 0},
		{"Caradhras", "s", 3, 1},
		{"Orome", "q", 3, 0},
		{"Fëanor", "q", 3, 0},
		{"Ancalima", "q", 4, 1},
		{"Elentári", "q", 4, 2},
		{"Denethor", "s", 3, 0},
		{"Periannath", "s", 4, 2},
		{"Ecthelion", "s", 4, 1},
		{"Pelargir", "s", 3, 1},
		{"silivren", "s", 3, 1},
		{"andúne", "q", 3, 1},
		{"dûn", "s", 1, 0},
		{"Udûn", "s", 2, 0},
		{"Gondolîn", "s", 3, 0},
		{"Mîriel", "s", 3, 0},
		{"Bragollach", "s", 3, 1},
		{"Thranduil", "s", 2, 0},
		{"Lhongant", "s", 2, 0},
		{"Rhovanion", "s", 4, 1},
		{"Fladrif", "s", 2, 0},
		{"Galadriel", "s", 4, 1},
		{"Imladris", "s", 3, 1},
		{"Quenta", "q", 2, 0},
		{"Valaquenta", "q", 4, 2},
		{"Alqualondë", "q", 4, 2},
		{"Valaina", "q", 3, 1},
	}

	for _, tc := range corpus {
		syls, stressIdx := Syllabify(tc.word, tc.lang)
		if len(syls) != tc.wantCount || stressIdx != tc.wantStress {
			t.Errorf("%s (%s): got count=%d stress=%d (%v), want count=%d stress=%d",
				tc.word, tc.lang, len(syls), stressIdx, syllableTexts(syls), tc.wantCount, tc.wantStress)
		}
	}
}

// TestCanonicalAndKokoroIPA verifies parity with pronouncing-elvish's Appendix E
// canonical IPA and Kokoro-adapted phoneme golden vectors.
func TestCanonicalAndKokoroIPA(t *testing.T) {
	cases := []struct {
		word      string
		lang      string
		canonical string
		kokoro    string
	}{
		{"Isildur", "q", "iˈsildur", "iˈsilduɾ"},
		{"Namárië", "q", "naˈmaːriɛ", "naˈmaːɾiɛ"},
		{"Caradhras", "s", "kaˈraðras", "kaˈɾaðɾas"},
		{"Eärendil", "q", "ɛaˈrɛndil", "ɛaˈɾɛndil"},
		{"Bragollach", "s", "braˈɡɔllax", "bɾaˈɡɔllax"},
		{"Carcharoth", "s", "ˈkarxarɔθ", "ˈkaɾxaɾɔθ"},
		{"Rochand", "s", "ˈrɔxand", "ˈɾɔxand"},
		{"alph", "s", "ˈalf", "ˈalf"},
		{"Ephel", "s", "ˈɛfɛl", "ˈɛfɛl"},
		{"Fladrif", "s", "ˈfladriv", "ˈfladɾiv"},
		{"Nindalf", "s", "ˈnindalv", "ˈnindalv"},
		{"Ioreth", "s", "ˈjɔrɛθ", "ˈjɔɾɛθ"},
		{"Iarwain", "s", "ˈjarwaɪn", "ˈjaɾwaɪn"},
		{"Ioreth", "q", "ˈiɔrɛθ", "ˈiɔɾɛθ"},
		{"Lhongant", "s", "ˈl̥ɔŋɡant", "ˈlhɔŋɡant"},
		{"Rhovanion", "s", "r̥ɔˈvaniɔn", "ɾhɔˈvaniɔn"},
		{"Hwesta", "q", "ˈʍɛsta", "ˈhwɛsta"},
		{"Hyarmen", "q", "ˈçarmɛn", "ˈçaɾmɛn"},
		{"Hyarmentir", "q", "çarˈmɛntir", "çaɾˈmɛntiɾ"},
		{"Barad-dûr", "s", "ˈbarad ˈduːr", "ˈbaɾad ˈduːɾ"},
		{"Belegaer", "s", "ˈbɛlɛɡaɪr", "ˈbɛlɛɡaɪɾ"},
		{"Belegaer", "q", "bɛˈlɛɡaɛr", "bɛˈlɛɡaɛɾ"},
		{"Oiolossë", "q", "ɔɪɔˈlɔssɛ", "ɔɪɔˈlɔssɛ"},
		{"Oiolossë", "s", "ɔiɔˈlɔssɛ", "ɔiɔˈlɔssɛ"},
		{"Araw", "s", "ˈaraʊ", "ˈaɾaʊ"},
		{"Quenya", "q", "ˈkwɛnja", "ˈkwɛnja"},
		{"Quenta", "q", "ˈkwɛnta", "ˈkwɛnta"},
		{"Valaquenta", "q", "valaˈkwɛnta", "valaˈkwɛnta"},
		{"Valaina", "q", "vaˈlaɪna", "vaˈlaɪna"},
		{"Thranduil", "s", "ˈθranduɪl", "ˈθɾanduɪl"},
	}

	for _, tc := range cases {
		t.Run(tc.word+"_"+tc.lang, func(t *testing.T) {
			a := AnalyzeWord(tc.word, tc.lang)
			if !a.Supported {
				t.Fatalf("AnalyzeWord(%q, %q) unsupported", tc.word, tc.lang)
			}
			if a.CanonicalPhonemes != tc.canonical {
				t.Errorf("canonical IPA(%q, %q) = %q, want %q (syllables=%s)",
					tc.word, tc.lang, a.CanonicalPhonemes, tc.canonical, a.Formatted)
			}
			if a.KokoroPhonemes != tc.kokoro {
				t.Errorf("kokoro IPA(%q, %q) = %q, want %q", tc.word, tc.lang, a.KokoroPhonemes, tc.kokoro)
			}
		})
	}
}

func TestAnalyzeTextMultiWord(t *testing.T) {
	p := AnalyzeText("Elen síla lúmenn' omentielvo", "quenya")
	if p.Syllables != "E.len SÍ.la LÚ.menn o.men.ti.EL.vo" {
		t.Errorf("Syllables = %q", p.Syllables)
	}
	if !strings.Contains(p.CanonicalPhonemes, "ˈsiːla") {
		t.Errorf("CanonicalPhonemes = %q, missing ˈsiːla", p.CanonicalPhonemes)
	}
	if len(p.Words) != 4 {
		t.Errorf("len(Words) = %d, want 4", len(p.Words))
	}
}

func TestAllCitedRuleIDsExistInEldamo(t *testing.T) {
	idx := loadTestIndex(t)
	for _, id := range AllCitedRuleIDs {
		w, ok := idx.GetWord(id)
		if !ok || w == nil {
			t.Errorf("cited Eldamo rule ID %q not found in data/eldamo.jsonl.gz", id)
		}
	}
}

func TestCheckPhonotactics_Collisions(t *testing.T) {
	idx := loadTestIndex(t)

	// Exact collision on Q. elen
	rep, err := Check(idx, "elen", "q", nil)
	if err != nil {
		t.Fatalf("Check(elen) failed: %v", err)
	}
	if !rep.Valid {
		t.Errorf("expected valid Quenya word 'elen', violations=%+v", rep.Violations)
	}
	if len(rep.Collisions) == 0 || rep.Collisions[0].MatchType != "exact" {
		t.Errorf("expected exact collision for 'elen', got %+v", rep.Collisions)
	}

	// Diacritic-folded collision on ASCII 'namarie' -> Q. namárië
	repFold, err := Check(idx, "namarie", "quenya", nil)
	if err != nil {
		t.Fatalf("Check(namarie) failed: %v", err)
	}
	foundFolded := false
	for _, c := range repFold.Collisions {
		if c.MatchType == "diacritic_folded" && strings.Contains(strings.ToLower(c.Word), "namári") {
			foundFolded = true
			break
		}
	}
	if !foundFolded {
		t.Errorf("expected diacritic_folded collision for 'namarie' -> namárië, got %+v", repFold.Collisions)
	}
}

func TestCheckPhonotactics_QuenyaRules(t *testing.T) {
	idx := loadTestIndex(t)

	t.Run("attested classical Quenya forms have zero violations", func(t *testing.T) {
		for _, w := range []string{"Eldamar", "Alqualondë", "Hyarmentir", "Valaquenta", "Elentári", "Namárië"} {
			rep, err := Check(idx, w, "q", nil)
			if err != nil {
				t.Fatalf("Check(%q) err: %v", w, err)
			}
			if !rep.Valid {
				t.Errorf("Check(%q) unexpected violations: %+v", w, rep.Violations)
			}
		}
	})

	t.Run("TaN-RuSeL final consonant and final cluster filter", func(t *testing.T) {
		for _, bad := range []string{"elend", "calmak", "silam", "aramp"} {
			rep, err := Check(idx, bad, "q", nil)
			if err != nil {
				t.Fatalf("Check(%q) err: %v", bad, err)
			}
			if rep.Valid {
				t.Errorf("Check(%q) expected violation, got valid", bad)
			}
			if !hasFindingCode(rep.Violations, "q_final_consonant") && !hasFindingCode(rep.Violations, "q_final_cluster") {
				t.Errorf("Check(%q) violations = %+v, want q_final_consonant or q_final_cluster", bad, rep.Violations)
			}
		}
	})

	t.Run("illegal medial clusters and known sound shifts", func(t *testing.T) {
		cases := []struct {
			word     string
			wantCode string
			inWarn   bool
			wantRule string
		}{
			{"armba", "q_illegal_medial_cluster", false, ""},
			{"aryra", "q_illegal_medial_cluster", false, ""},
			{"canma", "q_cluster_nm", false, RuleQNMToNW},
			{"asra", "q_cluster_sr", false, RuleQSRToSS},
			{"azma", "q_cluster_sm_zm", true, RuleQZAssimilatedMN},
			{"arla", "q_cluster_rl_lr", true, RuleQRLToLL},
		}
		for _, tc := range cases {
			rep, err := Check(idx, tc.word, "q", nil)
			if err != nil {
				t.Fatalf("Check(%q) err: %v", tc.word, err)
			}
			list := rep.Violations
			if tc.inWarn {
				list = rep.Warnings
			}
			if !hasFindingCode(list, tc.wantCode) {
				t.Errorf("Check(%q) missing %s (violations=%+v warnings=%+v)", tc.word, tc.wantCode, rep.Violations, rep.Warnings)
			}
			if tc.wantRule != "" {
				foundRule := false
				for _, f := range list {
					if f.RuleID == tc.wantRule && f.RuleTitle != "" {
						foundRule = true
					}
				}
				if !foundRule {
					t.Errorf("Check(%q) expected grounded rule_id=%s with non-empty RuleTitle in %+v", tc.word, tc.wantRule, list)
				}
			}
		}
	})

	t.Run("final compound vowel shortening (már -> -mar)", func(t *testing.T) {
		rep, err := Check(idx, "Eldamár", "q", []string{"elda", "már"})
		if err != nil {
			t.Fatalf("Check(Eldamár) err: %v", err)
		}
		if !hasFindingCode(rep.Warnings, "q_final_vowel_shortening") {
			t.Errorf("expected q_final_vowel_shortening warning, got %+v", rep.Warnings)
		}
	})
}

func TestCheckPhonotactics_SindarinRules(t *testing.T) {
	idx := loadTestIndex(t)

	t.Run("attested classical Sindarin forms have zero violations", func(t *testing.T) {
		for _, w := range []string{"Imladris", "Caradhras", "Galadriel", "Pelargir", "Lhongant", "Barad-dûr", "Mordor"} {
			rep, err := Check(idx, w, "s", nil)
			if err != nil {
				t.Fatalf("Check(%q) err: %v", w, err)
			}
			if !rep.Valid {
				t.Errorf("Check(%q) unexpected violations: %+v", w, rep.Violations)
			}
		}
		// Barad-dûr has monosyllabic 'dûr' component -> no polysyllabic circumflex warning!
		bd, _ := Check(idx, "Barad-dûr", "s", nil)
		if hasFindingCode(bd.Warnings, "s_polysyllabic_circumflex") {
			t.Errorf("Barad-dûr should NOT trigger s_polysyllabic_circumflex: %+v", bd.Warnings)
		}
	})

	t.Run("lenition reminder on cirdant -> *círdhant", func(t *testing.T) {
		rep, err := Check(idx, "cirdant", "s", []string{"cair", "dant"})
		if err != nil {
			t.Fatalf("Check(cirdant) err: %v", err)
		}
		if !hasFindingCode(rep.Warnings, "s_compound_lenition") {
			t.Errorf("expected s_compound_lenition warning on cirdant, got %+v", rep.Warnings)
		}

		// Lenited form círdhant should NOT trigger s_compound_lenition.
		okRep, err := Check(idx, "círdhant", "s", []string{"cair", "dant"})
		if err != nil {
			t.Fatalf("Check(círdhant) err: %v", err)
		}
		if hasFindingCode(okRep.Warnings, "s_compound_lenition") {
			t.Errorf("círdhant should NOT trigger s_compound_lenition, got %+v", okRep.Warnings)
		}
	})

	t.Run("nasal-blocked lenition exceptions (Mordor < mor + dôr/√NDOR, círdúnad < cair + dûn/√NDŪ)", func(t *testing.T) {
		// Find S. dôr and S. dûn IDs via search to exercise real ancestor nasal-stop detection.
		repMordor, err := Check(idx, "Mordor", "s", []string{"mor", "dôr"})
		if err != nil {
			t.Fatalf("Check(Mordor) err: %v", err)
		}
		if hasFindingCode(repMordor.Warnings, "s_compound_lenition") {
			t.Errorf("Mordor should NOT suggest *Mordhor (nasal-blocked): %+v", repMordor.Warnings)
		}

		repOver, err := Check(idx, "Mordhor", "s", []string{"mor", "dôr"})
		if err != nil {
			t.Fatalf("Check(Mordhor) err: %v", err)
		}
		if !hasFindingCode(repOver.Warnings, "s_nasal_blocked_lenition") {
			t.Errorf("expected s_nasal_blocked_lenition warning on *Mordhor, got warnings=%+v resolved=%+v",
				repOver.Warnings, repOver.ResolvedElements)
		}

		// círdúnad (cair + dûn < √NDŪ): nasal-blocked, must not suggest *círdhúnad
		repCirdun, err := Check(idx, "círdúnad", "s", []string{"cair", "dûn"})
		if err != nil {
			t.Fatalf("Check(círdúnad) err: %v", err)
		}
		if hasFindingCode(repCirdun.Warnings, "s_compound_lenition") {
			t.Errorf("círdúnad should NOT trigger s_compound_lenition (dûn < √NDŪ is nasal-blocked): %+v", repCirdun.Warnings)
		}
		repCirdhun, err := Check(idx, "círdhúnad", "s", []string{"cair", "dûn"})
		if err != nil {
			t.Fatalf("Check(círdhúnad) err: %v", err)
		}
		if !hasFindingCode(repCirdhun.Warnings, "s_nasal_blocked_lenition") {
			t.Errorf("expected s_nasal_blocked_lenition warning on *círdhúnad, got %+v", repCirdhun.Warnings)
		}
	})

	t.Run("polysyllabic vowel shortening and circumflex warnings (cair -> cír-, pêl -> pel-, rîdh -> -ridh)", func(t *testing.T) {
		repCair, err := Check(idx, "cairdan", "s", []string{"cair", "tân"})
		if err != nil {
			t.Fatalf("Check(cairdan) err: %v", err)
		}
		if !hasFindingCode(repCair.Warnings, "s_pretonic_ai_shortening") {
			t.Errorf("expected s_pretonic_ai_shortening on cairdan, got %+v", repCair.Warnings)
		}

		repPel, err := Check(idx, "pêlrîdh", "s", []string{"pêl", "rîdh"})
		if err != nil {
			t.Fatalf("Check(pêlrîdh) err: %v", err)
		}
		if !hasFindingCode(repPel.Warnings, "s_polysyllabic_circumflex") {
			t.Errorf("expected s_polysyllabic_circumflex on pêlrîdh, got %+v", repPel.Warnings)
		}
	})

	t.Run("primary-verb gerund mismatch (-ed¹ vs -ad¹)", func(t *testing.T) {
		// Find a primary Sindarin verb (e.g., S. dag- or S. ped-).
		verbs, err := idx.SearchWithOptions("ped-", index.SearchOptions{
			Languages: []string{"s"},
			Speech:    "vb",
			SearchIn:  "head",
		})
		if err != nil || len(verbs) == 0 {
			t.Skip("S. ped- not found in index")
		}
		repBad, err := Check(idx, "cirpedad", "s", []string{"cair", verbs[0].Word.ID})
		if err != nil {
			t.Fatalf("Check(cirpedad) err: %v", err)
		}
		if !hasFindingCode(repBad.Warnings, "s_primary_verb_gerund") {
			t.Errorf("expected s_primary_verb_gerund warning on cirpedad, got %+v", repBad.Warnings)
		}

		repGood, err := Check(idx, "círbeded", "s", []string{"cair", verbs[0].Word.ID})
		if err != nil {
			t.Fatalf("Check(círbeded) err: %v", err)
		}
		if hasFindingCode(repGood.Warnings, "s_primary_verb_gerund") {
			t.Errorf("círbeded should NOT trigger s_primary_verb_gerund, got %+v", repGood.Warnings)
		}
	})

	t.Run("rejects unsupported language cleanly", func(t *testing.T) {
		if _, err := Check(idx, "ash", "bs", nil); err == nil {
			t.Error("expected error for unsupported language 'bs'")
		}
	})

	_ = reflect.DeepEqual
}
