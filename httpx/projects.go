package httpx

import (
	"fmt"
	"net/url"
	"strings"
)

// Project is one of the projects in the shell's "all projects" dialog (shell.css): its name, its
// address and its icon (the project's /static/favicon.svg); Current marks the page's own project.
type Project struct {
	Name, URL, Icon string
	Current         bool
}

// ParseProjects reads the projects of the dialog from a setting such as GREY_PROJECTS:
// "Name|https://host,Name|https://host" (commas between projects, the name before |). self is the
// running project's public URL: the project on its host is Current. An empty setting gives none.
func ParseProjects(setting, self string) ([]Project, error) {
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
		out = append(out, Project{Name: name, URL: raw, Icon: raw + "/static/favicon.svg", Current: u.Host == selfHost})
	}
	return out, nil
}
