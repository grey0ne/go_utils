package httpx

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Project is one of the projects in the shell's "all projects" dialog (shell.css): its name, its
// address and its icon — a same-origin path of ProjectIcons (the icons are embedded here: a page's
// CSP loads images of its own origin only); Current marks the page's own project.
type Project struct {
	Name, URL, Icon string
	Current         bool
}

// DefaultProjects is the list of the dialog shared by every project, in the format of ParseProjects:
// the Grey services (the public projects — sites and games for everyone — are not in it). A new
// service is added here (with its icon in assets/projects), not in the projects' settings.
const DefaultProjects = "Почта|https://mail.grey.one,Cloud|https://cloud.grey.one,Metrics|https://metrics.grey.one," +
	"Money|https://money.grey.one,Feedback|https://feedback.grey.one,Todo|https://todo.grey.one,KB|https://kb.grey.one," +
	"CI|https://ci.grey.one,Agents|https://ap.grey.one,ID|https://id.grey.one,Vault|https://vault.grey.one"

// NoProjects as the setting gives no dialog (the page has no "all projects" button).
const NoProjects = "-"

// ParseProjects reads the projects of the dialog from a setting such as GREY_PROJECTS:
// "Name|https://host,Name|https://host" (commas between projects, the name before |). self is the
// running project's public URL: the project on its host is Current. An empty setting gives
// DefaultProjects (a project overrides the list only by setting its own); NoProjects gives none.
func ParseProjects(setting, self string) ([]Project, error) {
	switch strings.TrimSpace(setting) {
	case "":
		setting = DefaultProjects
	case NoProjects:
		return nil, nil
	}
	var out []Project
	selfHost := ""
	if u, err := url.Parse(self); err == nil {
		selfHost = u.Host
	}
	for _, item := range strings.Split(setting, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		name, raw, ok := strings.Cut(item, "|")
		name, raw = strings.TrimSpace(name), strings.TrimRight(strings.TrimSpace(raw), "/")
		u, err := url.Parse(raw)
		if !ok || name == "" || err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" {
			return nil, fmt.Errorf("projects: %q: want Name|https://host", item)
		}
		out = append(out, Project{Name: name, URL: raw, Icon: ProjectIcon(u.Host), Current: u.Host == selfHost})
	}
	return out, nil
}

// ProjectIconsPrefix: where ShellRoutes serves the icons of the projects.
const ProjectIconsPrefix = "/static/grey-projects/"

// ProjectIcon is the path of a project's icon by its host (a dev host "dev.<host>" has the icon of
// <host>; a project with no icon here gets default.svg). A new project adds its favicon as
// assets/projects/<host>.svg.
func ProjectIcon(host string) string {
	host = strings.TrimPrefix(strings.ToLower(host), "dev.")
	if h, _, ok := strings.Cut(host, ":"); ok {
		host = h
	}
	if _, ok := projectIcons[host+".svg"]; ok {
		return ProjectIconsPrefix + host + ".svg"
	}
	return ProjectIconsPrefix + "default.svg"
}

var projectIcons = func() map[string]http.Handler {
	entries, err := assets.ReadDir("assets/projects")
	if err != nil {
		panic(err)
	}
	out := map[string]http.Handler{}
	for _, e := range entries {
		out[e.Name()] = asset("projects/"+e.Name(), "image/svg+xml")
	}
	return out
}()

// ProjectIcons serves the icons of ProjectIcon under ProjectIconsPrefix (mounted by ShellRoutes).
var ProjectIcons http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	h, ok := projectIcons[strings.TrimPrefix(r.URL.Path, ProjectIconsPrefix)]
	if !ok {
		http.NotFound(w, r)
		return
	}
	// opened by itself, an SVG is a document: nothing in it may run
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	h.ServeHTTP(w, r)
})
