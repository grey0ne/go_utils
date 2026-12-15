package service

import (
	"regexp"
	"strings"
	"testing"

	designsystem "github.com/grey0ne/go_utils/design_systems"
)

func TestContract(t *testing.T) {
	if err := designsystem.Check(System); err != nil {
		t.Fatal(err)
	}
}

// themes: the hex values of the tokens in light (the first :root) and dark (the :root of the
// prefers-color-scheme block); var(--x, #fallback) counts as its fallback (a project's brand).
func themes(t *testing.T) (light, dark map[string]string) {
	css, err := files.ReadFile("tokens.css")
	if err != nil {
		t.Fatal(err)
	}
	s := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(css), "")
	i := strings.Index(s, "@media (prefers-color-scheme: dark)")
	if i < 0 {
		t.Fatal("no dark theme")
	}
	decl := regexp.MustCompile(`--([a-z0-9-]+):\s*([^;]+);`)
	parse := func(block string) map[string]string {
		m := map[string]string{}
		for _, d := range decl.FindAllStringSubmatch(block, -1) {
			v := strings.TrimSpace(d[2])
			if f := regexp.MustCompile(`^var\(--[a-z0-9-]+,\s*(#[0-9a-fA-F]{6})\)$`).FindStringSubmatch(v); f != nil {
				v = f[1]
			}
			m[d[1]] = v
		}
		return m
	}
	light = parse(s[:i])
	dark = map[string]string{}
	for k, v := range light {
		dark[k] = v
	}
	for k, v := range parse(s[i:]) {
		dark[k] = v
	}
	return light, dark
}

// TestContrast: text of the system on its surfaces reads at WCAG AA (4.5:1) in both themes.
func TestContrast(t *testing.T) {
	pairs := [][2]string{
		{"text", "bg"}, {"text", "surface"}, {"muted", "surface"}, {"muted", "bg"},
		{"accent", "surface"}, {"accent", "bg"}, {"accent-text", "accent"},
		{"danger", "surface"}, {"success", "surface"}, {"warning", "surface"}, {"danger-text", "danger"},
		{"danger", "danger-soft"}, {"success", "success-soft"}, {"warning", "warning-soft"},
	}
	light, dark := themes(t)
	for theme, tokens := range map[string]map[string]string{"light": light, "dark": dark} {
		for _, p := range pairs {
			ratio, err := Contrast(tokens[p[0]], tokens[p[1]])
			if err != nil {
				t.Fatalf("%s --%s/--%s: %v", theme, p[0], p[1], err)
			}
			if ratio < 4.5 {
				t.Errorf("%s: --%s on --%s is %.2f:1, below 4.5:1", theme, p[0], p[1], ratio)
			}
		}
	}
}

// TestGallery: every class of the catalogue is one the system (or the shell, or the gallery's own
// stylesheet) styles, so the catalogue shows nothing that does not exist.
func TestGallery(t *testing.T) {
	html, _ := files.ReadFile("gallery.html")
	own, _ := files.ReadFile("gallery.css")
	css := string(System.CSS()) + string(own)
	for _, m := range regexp.MustCompile(`class="([^"]+)"`).FindAllStringSubmatch(string(html), -1) {
		for _, c := range strings.Fields(m[1]) {
			if strings.HasPrefix(c, "shell") || strings.HasPrefix(c, "gallery-") {
				continue
			}
			if !regexp.MustCompile(`\.` + regexp.QuoteMeta(c) + `\b`).MatchString(css) {
				t.Errorf("gallery: the class %q is styled nowhere", c)
			}
		}
	}
}

func TestSurfacesInSync(t *testing.T) {
	light, dark := themes(t)
	if lightSurfaces[0] != light["bg"] || lightSurfaces[1] != light["surface"] || darkSurfaces[0] != dark["bg"] || darkSurfaces[1] != dark["surface"] {
		t.Fatal("brand.go's surfaces differ from tokens.css")
	}
}

func TestCheckBrand(t *testing.T) {
	light, dark := themes(t)
	if err := CheckBrand(Brand{Light: light["accent"], Dark: dark["accent"]}); err != nil {
		t.Fatalf("the default accent: %v", err)
	}
	if err := CheckBrand(Brand{Light: "#7c4dde", Dark: "#a37fff"}); err != nil {
		t.Fatalf("a purple brand: %v", err)
	}
	if err := CheckBrand(Brand{Light: "#ffed00", Dark: "#ffed00"}); err == nil {
		t.Fatal("a yellow brand on white passed")
	}
	if err := CheckBrand(Brand{Light: "blue", Dark: "#a37fff"}); err == nil {
		t.Fatal("a named colour passed")
	}
}
