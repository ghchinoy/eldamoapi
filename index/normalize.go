package index

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// FoldDiacritics normalizes Unicode text to lowercase ASCII-equivalent letters
// by stripping combining diacritical marks (NFD decomposition) and folding
// common Tolkien/Elvish special letters (þ→th, ð→dh, æ→ae, œ→oe, ŋ→ng, etc.).
// Pure-ASCII inputs take a fast path without NFD allocation.
func FoldDiacritics(s string) string {
	asciiOnly := true
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			asciiOnly = false
			break
		}
	}
	if asciiOnly {
		return strings.ToLower(s)
	}

	decomposed := norm.NFD.String(s)
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range decomposed {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		lr := unicode.ToLower(r)
		switch lr {
		case 'þ':
			b.WriteString("th")
		case 'ð':
			b.WriteString("dh")
		case 'æ':
			b.WriteString("ae")
		case 'œ':
			b.WriteString("oe")
		case 'ø':
			b.WriteByte('o')
		case 'ł':
			b.WriteByte('l')
		case 'ŋ':
			b.WriteString("ng")
		case 'ß':
			b.WriteString("ss")
		case 'ı':
			b.WriteByte('i')
		default:
			b.WriteRune(lr)
		}
	}
	return b.String()
}

// stripWordMarkers trims leading/trailing Eldamo structural markers (such as
// '*', '-', '√', '✶', 'ᴹ', 'ᴱ') so queries like "dil" or "sailindie" can match
// "-dil" or "*sailindië".
func stripWordMarkers(s string) string {
	return strings.Trim(s, "*-√✶ᴹᴱ°?!")
}

// languageAliases maps common human-readable language names and legacy prompt
// aliases to canonical Eldamo language codes.
var languageAliases = map[string]string{
	"quenya":            "q",
	"neo-quenya":        "nq",
	"neo quenya":        "nq",
	"neoquenya":         "nq",
	"middle quenya":     "mq",
	"middle-quenya":     "mq",
	"early quenya":      "eq",
	"early-quenya":      "eq",
	"qenya":             "eq",
	"ancient quenya":    "aq",
	"ancient-quenya":    "aq",
	"sindarin":          "s",
	"neo-sindarin":      "ns",
	"neo sindarin":      "ns",
	"neosindarin":       "ns",
	"old sindarin":      "os",
	"old-sindarin":      "os",
	"noldorin":          "n",
	"old noldorin":      "on",
	"old-noldorin":      "on",
	"early noldorin":    "en",
	"early-noldorin":    "en",
	"primitive":         "p",
	"primitive elvish":  "p",
	"primitive-elvish":  "p",
	"pc":                "p",
	"pe":                "p",
	"middle primitive":  "mp",
	"middle-primitive":  "mp",
	"early primitive":   "ep",
	"early-primitive":   "ep",
	"neo-primitive":     "np",
	"neo primitive":     "np",
	"telerin":           "t",
	"adunaic":           "ad",
	"khuzdul":           "kh",
	"gnomish":           "g",
	"valarin":           "val",
	"nandorin":          "nan",
	"ilkorin":           "ilk",
	"early ilkorin":     "eilk",
	"early-ilkorin":     "eilk",
	"westron":           "wes",
	"rohirric":          "roh",
	"black speech":      "bs",
	"black-speech":      "bs",
	"entish":            "ent",
	"avarin":            "av",
	"danian":            "dan",
	"doriathrin":        "ilk",
	"primitive adunaic": "pad",
	"primitive-adunaic": "pad",
}

// speechAliases maps common English part-of-speech names to canonical Eldamo
// speech codes.
var speechAliases = map[string]string{
	"noun":             "n",
	"verb":             "vb",
	"adjective":        "adj",
	"adverb":           "adv",
	"pronoun":          "pron",
	"preposition":      "prep",
	"conjunction":      "conj",
	"interjection":     "interj",
	"prefix":           "pref",
	"suffix":           "suf",
	"masculine-name":   "masc-name",
	"masculine name":   "masc-name",
	"feminine-name":    "fem-name",
	"feminine name":    "fem-name",
	"place name":       "place-name",
	"proper name":      "proper-name",
	"collective name":  "collective-name",
	"collective noun":  "collective-noun",
	"family name":      "family-name",
	"phonetic rule":    "phonetic-rule",
	"phonetic group":   "phonetic-group",
}

// NormalizeLanguage resolves common language names and aliases (such as
// "quenya", "sindarin", "Adûnaic", or legacy "pc") to canonical Eldamo codes.
func NormalizeLanguage(raw string) string {
	folded := FoldDiacritics(strings.TrimSpace(raw))
	if folded == "" {
		return ""
	}
	if code, ok := languageAliases[folded]; ok {
		return code
	}
	return folded
}

// NormalizeSpeech resolves common English part-of-speech names (such as "noun",
// "verb", "adjective") to canonical Eldamo speech codes ("n", "vb", "adj").
func NormalizeSpeech(raw string) string {
	folded := FoldDiacritics(strings.TrimSpace(raw))
	if folded == "" {
		return ""
	}
	if code, ok := speechAliases[folded]; ok {
		return code
	}
	return folded
}

// NormalizeCategory trims surrounding whitespace on an Eldamo category filter.
func NormalizeCategory(raw string) string {
	return strings.TrimSpace(raw)
}
