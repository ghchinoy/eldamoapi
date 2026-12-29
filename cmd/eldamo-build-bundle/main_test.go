package main

import (
	"slices"
	"strings"
	"testing"
)

const sampleEldamoXML = `<?xml version="1.0" encoding="UTF-8"?>
<word-data version="0.8.14">
  <word l="p" v="KAL" speech="root" gloss="shine" page-id="100">
    <ref v="KAL" source="PE17/100.001"/>
  </word>
  <word l="p" v="PEL" speech="root" gloss="fence, encircle" page-id="200">
    <word l="mp" v="PEL(ES)" speech="root" gloss="revolve" page-id="201">
      <ref v="PEL(ES)" source="Ety/PEL(ES).001"/>
    </word>
  </word>
  <word l="s" v="pêl" speech="n" gloss="fenced field" page-id="210">
    <deriv l="p" v="PEL"/>
    <ref v="pîl" source="PE17/100.002">
      <inflect form="plural"/>
    </ref>
    <ref v="pîl" source="PE17/100.003">
      <inflect form="plural"/>
    </ref>
  </word>
  <word l="s" v="dôr" speech="n" gloss="land" page-id="211"/>
  <word l="s" v="Pelennor" speech="place-name" gloss="Fenced Land" page-id="220">
    <element l="s" v="pêl"/>
    <element l="s" v="dôr"/>
  </word>
  <word l="mq" v="peler" speech="n" gloss="fenced field" page-id="230">
    <ref v="peler" source="Ety/PEL(ES).017">
      <deriv v="PEL(ES)" source="Ety/PEL(ES).001"/>
    </ref>
  </word>
  <word l="s" v="calar" speech="n" gloss="lamp" page-id="300">
    <deriv l="p" v="KAL"/>
    <word l="g" v="dant" speech="n" gloss="tooth" page-id="301">
      <deriv l="ep" v="DṆTṆ"/>
    </word>
  </word>
</word-data>`

func TestConvertWords_StructuredEdgesAndPrecursorShield(t *testing.T) {
	version, words, err := parseEldamoXML(strings.NewReader(sampleEldamoXML))
	if err != nil {
		t.Fatalf("parseEldamoXML error: %v", err)
	}
	if version != "0.8.14" {
		t.Errorf("version = %q, want 0.8.14", version)
	}
	flat := convertWords(words)
	byID := make(map[string]int, len(flat))
	for i, fw := range flat {
		byID[fw.ID] = i
	}

	// 1. Compound elements on Pelennor resolve to pêl (210) and dôr (211).
	pelennor := flat[byID["220"]]
	if !slices.Contains(pelennor.ElementIDs, "210") || !slices.Contains(pelennor.ElementIDs, "211") {
		t.Errorf("Pelennor ElementIDs = %v, want [210, 211]", pelennor.ElementIDs)
	}
	if !slices.Contains(pelennor.Elements, "s. pêl") || !slices.Contains(pelennor.Elements, "s. dôr") {
		t.Errorf("Pelennor Elements = %v, want [s. pêl, s. dôr]", pelennor.Elements)
	}

	// 2. Nested <ref><deriv source="Ety/PEL(ES).001"/> on peler resolves via
	//    nested precursor fallback to top-level p. PEL (200).
	peler := flat[byID["230"]]
	if !slices.Contains(peler.DerivIDs, "200") {
		t.Errorf("peler DerivIDs = %v, want [200]", peler.DerivIDs)
	}

	// 3. Declarative Precursor Shield: S. calar (300) keeps KAL (100) and
	//    does NOT inherit DṆTṆ from nested g. dant.
	calar := flat[byID["300"]]
	if !slices.Contains(calar.Derivs, "KAL") || !slices.Contains(calar.DerivIDs, "100") {
		t.Errorf("S. calar Derivs=%v DerivIDs=%v, want KAL/100", calar.Derivs, calar.DerivIDs)
	}
	if slices.Contains(calar.Derivs, "DṆTṆ") {
		t.Errorf("precursor leak: S. calar Derivs contains DṆTṆ: %v", calar.Derivs)
	}
	if !slices.Contains(calar.Precursors, "g. dant") {
		t.Errorf("S. calar Precursors = %v, want [g. dant]", calar.Precursors)
	}

	// 4. Attested <ref><inflect> forms extracted and deduplicated cleanly.
	pel := flat[byID["210"]]
	if len(pel.Inflections) != 1 || pel.Inflections[0].Form != "plural" || pel.Inflections[0].Word != "pîl" {
		t.Errorf("S. pêl Inflections = %+v, want 1 deduplicated plural pîl", pel.Inflections)
	}
}
