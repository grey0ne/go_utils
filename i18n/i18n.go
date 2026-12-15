// Package i18n localizes the server-rendered (htmx) pages: message catalogs in the format of the
// frontends' next-intl (messages/<lang>.json, nested keys, ICU {arg} / plural / select), the
// language of a request (cookie, then Accept-Language; or the path's prefix, see Prefixes),
// template functions and a language switch.
package i18n

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strings"
)

// Options of a Bundle.
type Options struct {
	// Default is the language used when nothing else matches and for keys missing in a
	// translation (e.g. "en"). Its catalog must exist.
	Default string
	// OnMissing, when set, is called for a key that is in no catalog (the key itself is shown).
	// Tests set it to fail on a typo in a template.
	OnMissing func(lang, key string)
}

// Bundle holds the catalogs of all languages. It is read-only after Load.
type Bundle struct {
	def       string
	langs     []string // default first, then by code
	catalogs  map[string]map[string]message
	locs      map[string]*Localizer
	onMissing func(lang, key string)
}

// Lang is a language the bundle has, with its own name for a switch ("Русский").
type Lang struct {
	Code string
	Name string
}

// Load reads every <lang>.json at the root of the sources ("en.json", "ru.json"); a key of a later
// source overrides an earlier one, so shared catalogs go first and the project's last. Nested
// objects are flattened with dots: {"Login": {"title": "Sign in"}} is the key "Login.title".
func Load(opts Options, sources ...fs.FS) (*Bundle, error) {
	b := &Bundle{def: normLang(opts.Default), catalogs: map[string]map[string]message{}, onMissing: opts.OnMissing}
	if b.def == "" {
		return nil, errors.New("i18n: no default language")
	}
	for _, src := range sources {
		files, err := fs.Glob(src, "*.json")
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			lang := normLang(strings.TrimSuffix(path.Base(f), ".json"))
			data, err := fs.ReadFile(src, f)
			if err != nil {
				return nil, err
			}
			var raw map[string]any
			if err := json.Unmarshal(data, &raw); err != nil {
				return nil, fmt.Errorf("i18n: %s: %w", f, err)
			}
			cat := b.catalogs[lang]
			if cat == nil {
				cat = map[string]message{}
				b.catalogs[lang] = cat
			}
			if err := flatten(cat, "", raw); err != nil {
				return nil, fmt.Errorf("i18n: %s: %w", f, err)
			}
		}
	}
	if _, ok := b.catalogs[b.def]; !ok {
		return nil, fmt.Errorf("i18n: no catalog of the default language %q", b.def)
	}
	for l := range b.catalogs {
		if l != b.def {
			b.langs = append(b.langs, l)
		}
	}
	sort.Strings(b.langs)
	b.langs = append([]string{b.def}, b.langs...)
	b.locs = make(map[string]*Localizer, len(b.langs))
	for _, l := range b.langs {
		b.locs[l] = &Localizer{b: b, lang: l}
	}
	return b, nil
}

func flatten(into map[string]message, prefix string, raw map[string]any) error {
	for k, v := range raw {
		key := k
		if prefix != "" {
			key = prefix + "." + k
		}
		switch v := v.(type) {
		case string:
			m, err := parseMessage(v)
			if err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			into[key] = m
		case map[string]any:
			if err := flatten(into, key, v); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s: a value must be a string or an object", key)
		}
	}
	return nil
}

func normLang(s string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), "_", "-"))
}

func baseLang(s string) string {
	if i := strings.IndexByte(s, '-'); i >= 0 {
		return s[:i]
	}
	return s
}

// Default is the default language.
func (b *Bundle) Default() string { return b.def }

// Langs lists the languages, the default first.
func (b *Bundle) Langs() []Lang {
	out := make([]Lang, len(b.langs))
	for i, l := range b.langs {
		out[i] = Lang{Code: l, Name: langName(l)}
	}
	return out
}

// Has reports whether the bundle has a catalog of exactly this language.
func (b *Bundle) Has(lang string) bool {
	_, ok := b.catalogs[normLang(lang)]
	return ok
}

// Find returns the bundle's language for a tag: the exact one ("pt-br"), else its base ("pt"),
// else "".
func (b *Bundle) Find(tag string) string {
	tag = normLang(tag)
	if _, ok := b.catalogs[tag]; ok {
		return tag
	}
	if _, ok := b.catalogs[baseLang(tag)]; ok {
		return baseLang(tag)
	}
	return ""
}

// Localizer returns the localizer of a language (the default one for an unknown language).
func (b *Bundle) Localizer(lang string) *Localizer {
	l := b.Find(lang)
	if l == "" {
		l = b.def
	}
	return b.locs[l]
}

// Check compares every translation with the default catalog: missing and extra keys, other
// arguments than the default message has, plural categories the language needs. Call it in a test.
func (b *Bundle) Check() error {
	var errs []string
	def := b.catalogs[b.def]
	for _, lang := range b.langs {
		cat := b.catalogs[lang]
		for _, key := range sortedKeys(cat) {
			m := cat[key]
			var ps []*choiceNode
			m.plurals(&ps)
			for _, p := range ps {
				for _, c := range requiredCategories(lang) {
					if _, ok := p.cases[c]; !ok {
						errs = append(errs, fmt.Sprintf("%s: %s: plural {%s} has no %q case", lang, key, p.arg, c))
					}
				}
			}
			if lang == b.def {
				continue
			}
			dm, ok := def[key]
			if !ok {
				errs = append(errs, fmt.Sprintf("%s: %s: not in %s", lang, key, b.def))
				continue
			}
			a, d := map[string]bool{}, map[string]bool{}
			m.argNames(a)
			dm.argNames(d)
			if !sameKeys(a, d) {
				errs = append(errs, fmt.Sprintf("%s: %s: arguments %v, %s has %v", lang, key, sortedKeys(a), b.def, sortedKeys(d)))
			}
		}
		if lang == b.def {
			continue
		}
		for _, key := range sortedKeys(def) {
			if _, ok := cat[key]; !ok {
				errs = append(errs, fmt.Sprintf("%s: %s: not translated", lang, key))
			}
		}
	}
	if len(errs) > 0 {
		return errors.New("i18n:\n" + strings.Join(errs, "\n"))
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func sameKeys(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

// PerLang builds something for every language, e.g. the parsed templates with the language's
// functions: pages, err := i18n.PerLang(bundle, func(l *i18n.Localizer) (*template.Template, error) {…}).
func PerLang[T any](b *Bundle, build func(*Localizer) (T, error)) (map[string]T, error) {
	out := make(map[string]T, len(b.langs))
	for _, l := range b.langs {
		v, err := build(b.Localizer(l))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", l, err)
		}
		out[l] = v
	}
	return out, nil
}

// Localizer translates into one language. A nil Localizer returns the keys.
type Localizer struct {
	b    *Bundle
	lang string
}

// Lang is the language code ("ru").
func (l *Localizer) Lang() string {
	if l == nil {
		return ""
	}
	return l.lang
}

// T translates a key. Arguments come in name/value pairs or as one map[string]any:
//
//	l.T("Login.signInTo", "name", app.Name)
//	l.T("Files.count", "count", n)
func (l *Localizer) T(key string, args ...any) string {
	m := l.lookup(key)
	if m == nil {
		return key
	}
	return m.render(l.lang, argMap(args), false)
}

// HTML translates a key whose message is HTML (e.g. with a link: "Read the <a href=\"/terms\">terms</a>");
// the message is trusted (it comes from the catalog), the arguments are escaped.
func (l *Localizer) HTML(key string, args ...any) template.HTML {
	m := l.lookup(key)
	if m == nil {
		return template.HTML(template.HTMLEscapeString(key))
	}
	return template.HTML(m.render(l.lang, argMap(args), true))
}

func (l *Localizer) lookup(key string) message {
	if l == nil {
		return nil
	}
	if m, ok := l.b.catalogs[l.lang][key]; ok {
		return m
	}
	if m, ok := l.b.catalogs[l.b.def][key]; ok {
		return m
	}
	if l.b.onMissing != nil {
		l.b.onMissing(l.lang, key)
	}
	return nil
}

func argMap(args []any) map[string]any {
	if len(args) == 1 {
		if m, ok := args[0].(map[string]any); ok {
			return m
		}
	}
	m := make(map[string]any, len(args)/2)
	for i := 0; i+1 < len(args); i += 2 {
		m[fmt.Sprint(args[i])] = args[i+1]
	}
	return m
}

// Funcs are the template functions of the language; parse the templates once per language with
// them (see PerLang):
//
//	{{t "Login.title"}}  {{t "Login.signInTo" "name" .Name}}  {{thtml "Login.consent"}}
//	<html lang="{{lang}}">  {{range langs}}<option value="{{.Code}}">{{.Name}}</option>{{end}}
func (l *Localizer) Funcs() template.FuncMap {
	return template.FuncMap{
		"t":     l.T,
		"thtml": l.HTML,
		"lang":  l.Lang,
		"langs": l.b.Langs,
		// The language in the path (PrefixMiddleware): {{lpath "/topics/x"}}, {{range alternates .Path}};
		// {{pathIn "en" .Path}} the canonical path in a language (hreflang, sitemaps); the language
		// switch: {{range switches .Path}} (its URL is SwitchPath, never pathIn: see SwitchPath).
		"lpath":      l.Path,
		"alternates": l.b.Alternates,
		"pathIn":     l.b.Path,
		"switchPath": l.b.SwitchPath,
		"switches":   l.Switches,
		// The language menu with the flags: {{langMenu .Path (t "Layout.language")}} (see Menu, MenuAssets).
		"langMenu": l.Menu,
	}
}

type ctxKey struct{}

// WithLocalizer stores the localizer of a request in its context (Middleware does it).
func WithLocalizer(ctx context.Context, l *Localizer) context.Context {
	return context.WithValue(ctx, ctxKey{}, l)
}

// FromContext returns the localizer of the request (nil, which returns the keys, outside Middleware).
func FromContext(ctx context.Context) *Localizer {
	l, _ := ctx.Value(ctxKey{}).(*Localizer)
	return l
}

// T translates in the language of the request: i18n.T(r.Context(), "Errors.notFound").
func T(ctx context.Context, key string, args ...any) string {
	return FromContext(ctx).T(key, args...)
}

var langNames = map[string]string{
	"en": "English", "ru": "Русский", "uk": "Українська", "be": "Беларуская", "de": "Deutsch",
	"fr": "Français", "es": "Español", "it": "Italiano", "pl": "Polski", "pt": "Português",
	"nl": "Nederlands", "sv": "Svenska", "tr": "Türkçe", "ka": "ქართული", "ja": "日本語",
	"zh": "中文", "ko": "한국어",
}

func langName(code string) string {
	if n, ok := langNames[code]; ok {
		return n
	}
	if n, ok := langNames[baseLang(code)]; ok {
		return n + " (" + code + ")"
	}
	return code
}
