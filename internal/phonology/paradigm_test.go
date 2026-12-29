package phonology

import (
	"strings"
	"testing"
)

func findPredicted(forms []PredictedForm, name string) (PredictedForm, bool) {
	for _, f := range forms {
		if f.Form == name {
			return f, true
		}
	}
	return PredictedForm{}, false
}

func TestBuildParadigm_AttestedAndPredicted(t *testing.T) {
	idx := loadTestIndex(t)

	t.Run("MQ. andon (3118961593) exposes oblique stem andond- and attested plural andondi", func(t *testing.T) {
		p, err := BuildParadigm(idx, ParadigmOptions{ID: "3118961593"})
		if err != nil {
			t.Fatalf("BuildParadigm(andon) err: %v", err)
		}
		if !p.Found || p.Stem != "andond-" {
			t.Fatalf("expected Found=true Stem=andond-, got %+v", p)
		}
		pl, ok := findPredicted(p.PredictedForms, "plural")
		if !ok || pl.Value != "andondi" {
			t.Errorf("predicted plural = %+v, want andondi", pl)
		}
		if p.TotalAttested == 0 {
			t.Errorf("expected attested inflections for andon, got 0")
		}
	})

	t.Run("unattested Quenya candidate reston with stem restond- predicts restondi", func(t *testing.T) {
		p, err := BuildParadigm(idx, ParadigmOptions{
			Word:     "reston",
			Language: "q",
			Speech:   "n",
			Stem:     "restond-",
		})
		if err != nil {
			t.Fatalf("BuildParadigm(reston) err: %v", err)
		}
		if p.Found {
			t.Errorf("expected Found=false for hypothetical 'reston'")
		}
		pl, ok := findPredicted(p.PredictedForms, "plural")
		if !ok || pl.Value != "restondi" {
			t.Errorf("reston plural = %+v, want restondi", pl)
		}
	})

	t.Run("S. cair (1507132685) surfaces attested plural cîr and class plural ciriath", func(t *testing.T) {
		p, err := BuildParadigm(idx, ParadigmOptions{ID: "1507132685"})
		if err != nil {
			t.Fatalf("BuildParadigm(cair) err: %v", err)
		}
		pl, ok := findPredicted(p.PredictedForms, "plural")
		if !ok || pl.Value != "cîr" {
			t.Errorf("cair plural = %+v, want cîr", pl)
		}
		cpl, ok := findPredicted(p.PredictedForms, "class-plural")
		if !ok || cpl.Value != "ciriath" {
			t.Errorf("cair class-plural = %+v, want ciriath", cpl)
		}
		sm, ok := findPredicted(p.PredictedForms, "soft-mutation")
		if !ok || sm.Value != "gair" {
			t.Errorf("cair soft-mutation = %+v, want gair", sm)
		}
	})

	t.Run("Sindarin primary verb rag- (3636684693) vs derived A-stem verb ortha- (2310777057)", func(t *testing.T) {
		rag, err := BuildParadigm(idx, ParadigmOptions{ID: "3636684693"})
		if err != nil {
			t.Fatalf("BuildParadigm(rag-) err: %v", err)
		}
		if rag.VerbClass != "primary_basic" {
			t.Errorf("rag- VerbClass = %q, want primary_basic", rag.VerbClass)
		}
		ger, ok := findPredicted(rag.PredictedForms, "gerund")
		if !ok || ger.Value != "raged" || ger.RuleID != RuleSGerundEd {
			t.Errorf("rag- gerund = %+v, want raged (rule %s)", ger, RuleSGerundEd)
		}

		ortha, err := BuildParadigm(idx, ParadigmOptions{ID: "2310777057"})
		if err != nil {
			t.Fatalf("BuildParadigm(ortha-) err: %v", err)
		}
		if ortha.VerbClass != "derived_a_stem" {
			t.Errorf("ortha- VerbClass = %q, want derived_a_stem", ortha.VerbClass)
		}
		oger, ok := findPredicted(ortha.PredictedForms, "gerund")
		if !ok || oger.Value != "orthad" || oger.RuleID != RuleSGerundAd {
			t.Errorf("ortha- gerund = %+v, want orthad (rule %s)", oger, RuleSGerundAd)
		}
	})

	t.Run("Q. rac- (610050725) surfaces attested passive participle rákina and primary class", func(t *testing.T) {
		rac, err := BuildParadigm(idx, ParadigmOptions{ID: "610050725"})
		if err != nil {
			t.Fatalf("BuildParadigm(rac-) err: %v", err)
		}
		if rac.VerbClass != "primary_basic" {
			t.Errorf("rac- VerbClass = %q, want primary_basic", rac.VerbClass)
		}
		pp, ok := findPredicted(rac.PredictedForms, "passive-participle")
		if !ok || pp.Value != "rácina" {
			t.Errorf("rac- passive-participle = %+v, want rácina", pp)
		}
		foundAtt := false
		for _, a := range rac.AttestedInflections {
			if strings.Contains(strings.ToLower(a.Word), "rákina") {
				foundAtt = true
			}
		}
		if !foundAtt {
			t.Errorf("expected attested rákina in %+v", rac.AttestedInflections)
		}
	})

	t.Run("Sindarin long ú/û i-affection preserves non-final ú (círdúnad -> círdúnaid, Dúnadan -> Dúnedain) and shifts final û -> ui", func(t *testing.T) {
		p, err := BuildParadigm(idx, ParadigmOptions{
			Word:     "círdúnad",
			Language: "ns",
			Speech:   "n",
		})
		if err != nil {
			t.Fatalf("BuildParadigm(círdúnad) err: %v", err)
		}
		pl, ok := findPredicted(p.PredictedForms, "plural")
		if !ok || pl.Value != "círdúnaid" {
			t.Errorf("círdúnad plural = %+v, want círdúnaid", pl)
		}

		// Direct unit check on sindarinIAffectionPlural against attested Eldamo forms.
		for _, tc := range []struct {
			in   string
			want string
		}{
			{"dúnadan", "dúnedain"},
			{"úgarth", "úgerth"},
			{"mûl", "muil"},
			{"fû", "fui"},
		} {
			if got := sindarinIAffectionPlural(tc.in); got != tc.want {
				t.Errorf("sindarinIAffectionPlural(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
	})

	t.Run("missing ID returns Found=false cleanly; missing both ID and word errors", func(t *testing.T) {
		p, err := BuildParadigm(idx, ParadigmOptions{ID: "999999999999"})
		if err != nil || p.Found {
			t.Errorf("expected Found=false nil err, got p=%+v err=%v", p, err)
		}
		if _, err := BuildParadigm(idx, ParadigmOptions{}); err == nil {
			t.Error("expected error when both ID and Word are empty")
		}
	})
}
