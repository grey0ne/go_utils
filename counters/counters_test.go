package counters

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSources(t *testing.T) {
	var none Config
	if none.Enabled() || none.ScriptSrc() != "" || none.FrameSrcDirective() != "" || none.Tag("/c.js") != "" {
		t.Error("no counters: no sources, no tag")
	}
	ga := Config{GoogleAnalytics: "G-X"}
	for _, host := range []string{"https://analytics.google.com", "https://*.analytics.google.com", "https://www.google.com", "https://*.google-analytics.com"} {
		if !strings.Contains(ga.ConnectSrc()+" ", " "+host+" ") {
			t.Errorf("GA connect-src without %s: %q", host, ga.ConnectSrc())
		}
	}
	if ga.FrameSrcDirective() != "" || strings.Contains(ga.ScriptSrc(), "yandex") {
		t.Errorf("GA only: %q %q", ga.FrameSrcDirective(), ga.ScriptSrc())
	}
	ym := Config{YandexMetrica: "1"}
	if !strings.Contains(ym.ImgSrc(), "https://cm.g.doubleclick.net") {
		t.Errorf("Metrica's cookie matching redirects to cm.g.doubleclick.net: %q", ym.ImgSrc())
	}
	if !strings.Contains(ym.ScriptSrc(), "https://yastatic.net") || ym.FrameSrcDirective() != "; frame-src blob: https://mc.yandex.ru https://mc.yandex.com" {
		t.Errorf("Metrica: %q %q", ym.ScriptSrc(), ym.FrameSrcDirective())
	}
	both := Config{YandexMetrica: "35", GoogleAnalytics: `G-"x`}
	if got := string(both.Tag("/static/counters.js?v=1")); got != `<script src="/static/counters.js?v=1" data-ym="35" data-ga="G-&#34;x" async></script>` {
		t.Errorf("tag: %s", got)
	}
}

func TestJS(t *testing.T) {
	w := httptest.NewRecorder()
	JS.ServeHTTP(w, httptest.NewRequest("GET", "/static/counters.js", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "dataset.ym") || w.Header().Get("ETag") == "" {
		t.Errorf("JS: %d %q", w.Code, w.Header())
	}
}
