package httpx

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestParseProjects(t *testing.T) {
	got, err := ParseProjects(" Почта|https://mail.grey.one/ , Money|https://money.grey.one,", "https://money.grey.one")
	want := []Project{
		{Name: "Почта", URL: "https://mail.grey.one", Icon: "/static/grey-projects/mail.grey.one.svg"},
		{Name: "Money", URL: "https://money.grey.one", Icon: "/static/grey-projects/money.grey.one.svg", Current: true},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := ParseProjects(" - ", "https://x"); err != nil || got != nil {
		t.Fatalf("none: %+v %v", got, err)
	}
	// an empty setting is the shared list; every project of it has an icon of its own
	def, err := ParseProjects("", "https://kb.grey.one")
	if err != nil || len(def) < 10 {
		t.Fatalf("default: %+v %v", def, err)
	}
	current := 0
	for _, p := range def {
		if p.Icon == ProjectIconsPrefix+"default.svg" {
			t.Errorf("%s: no icon", p.URL)
		}
		if p.Current {
			current++
		}
	}
	if current != 1 {
		t.Errorf("current: %d", current)
	}
	for _, public := range []string{"grey.one", "terra.grey.one", "rhouse.grey.one", "drawr.app", "meta-game.io", "odaq.grey.one"} {
		if strings.Contains(DefaultProjects, "https://"+public+",") || strings.HasSuffix(DefaultProjects, "https://"+public) {
			t.Errorf("public %s in the default list", public)
		}
	}
	for _, bad := range []string{"Money", "|https://x", "X|javascript:alert(1)", "X|ftp://x", "X|https://"} {
		if _, err := ParseProjects(bad, ""); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestProjectIcons(t *testing.T) {
	for host, want := range map[string]string{
		"kb.grey.one": "kb.grey.one.svg", "dev.todo.grey.one": "todo.grey.one.svg", "MAIL.grey.one:443": "mail.grey.one.svg",
		"example.com": "default.svg",
	} {
		if got := ProjectIcon(host); got != ProjectIconsPrefix+want {
			t.Errorf("%s: %s", host, got)
		}
	}
	mux := http.NewServeMux()
	ShellRoutes(mux)
	for _, name := range []string{"kb.grey.one.svg", "default.svg"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", ProjectIconsPrefix+name, nil))
		if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/svg+xml" || !strings.HasPrefix(rec.Body.String(), "<svg") ||
			!strings.Contains(rec.Header().Get("Content-Security-Policy"), "sandbox") {
			t.Fatalf("%s: %d %v", name, rec.Code, rec.Header())
		}
	}
	for _, bad := range []string{"nope.svg", "..%2fshell.css", "projects"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", ProjectIconsPrefix+bad, nil))
		if rec.Code != 404 {
			t.Fatalf("%s: %d", bad, rec.Code)
		}
	}
	// every icon is a plain picture: no scripts, links or external resources
	for name := range projectIcons {
		b, _ := assets.ReadFile("assets/projects/" + name)
		s := strings.ToLower(string(b))
		if regexpOn.MatchString(s) {
			t.Errorf("%s: an event handler", name)
		}
		for _, bad := range []string{"<script", "href", "<foreignobject", "<image", "url("} {
			if strings.Contains(s, bad) {
				t.Errorf("%s: %s", name, bad)
			}
		}
		if len(b) > 4096 {
			t.Errorf("%s: %d bytes", name, len(b))
		}
	}
}

var regexpOn = regexp.MustCompile(`\son[a-z]+\s*=`)
