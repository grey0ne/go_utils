package i18n

import "math"

var validCategory = map[string]bool{"zero": true, "one": true, "two": true, "few": true, "many": true, "other": true}

// pluralRules: the CLDR cardinal rules of the languages the projects may use, by base language.
// A language not listed counts as English (one / other).
var pluralRules = map[string]func(i int64, frac bool) string{
	"en": oneOther, "de": oneOther, "es": oneOther, "it": oneOther, "nl": oneOther, "sv": oneOther,
	"ru": eastSlavic, "uk": eastSlavic, "be": eastSlavic,
	"pl": polish,
	"fr": func(i int64, _ bool) string {
		if i == 0 || i == 1 {
			return "one"
		}
		return "other"
	},
	"ja": onlyOther, "zh": onlyOther, "ko": onlyOther, "tr": oneOther, "ka": oneOther,
}

// pluralCategories: the categories a translation of a plural must have (Bundle.Check).
var pluralCategories = map[string][]string{
	"ru": {"one", "few", "many"}, "uk": {"one", "few", "many"}, "be": {"one", "few", "many"},
	"pl": {"one", "few", "many"}, "ja": nil, "zh": nil, "ko": nil,
}

func requiredCategories(lang string) []string {
	if c, ok := pluralCategories[baseLang(lang)]; ok {
		return c
	}
	return []string{"one"}
}

func pluralCategory(lang string, x float64) string {
	rule, ok := pluralRules[baseLang(lang)]
	if !ok {
		rule = oneOther
	}
	x = math.Abs(x)
	i := int64(x)
	return rule(i, x != math.Trunc(x))
}

func oneOther(i int64, frac bool) string {
	if i == 1 && !frac {
		return "one"
	}
	return "other"
}

func onlyOther(int64, bool) string { return "other" }

func eastSlavic(i int64, frac bool) string {
	switch {
	case frac:
		return "other"
	case i%10 == 1 && i%100 != 11:
		return "one"
	case i%10 >= 2 && i%10 <= 4 && (i%100 < 12 || i%100 > 14):
		return "few"
	}
	return "many"
}

func polish(i int64, frac bool) string {
	switch {
	case frac:
		return "other"
	case i == 1:
		return "one"
	case i%10 >= 2 && i%10 <= 4 && (i%100 < 12 || i%100 > 14):
		return "few"
	}
	return "many"
}
