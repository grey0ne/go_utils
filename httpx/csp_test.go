package httpx

import "testing"

func TestCSP(t *testing.T) {
	if got, want := (CSP{}).String(), "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; font-src 'self'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'; object-src 'none'"; got != want {
		t.Fatalf("base:\n%s\n%s", got, want)
	}
	counters := CSP{Script: []string{"https://mc.yandex.ru"}, Img: []string{"https://mc.yandex.ru"}, Frame: []string{"blob:", "https://mc.yandex.ru"}}
	c := CSP{Img: []string{"https:", "https://mc.yandex.ru"}, Script: []string{"'wasm-unsafe-eval'"}, Media: []string{"blob:"},
		FrameAncestors: []string{"'self'"}, FormAction: []string{"https://id.grey.one"}}.With(counters)
	want := "default-src 'self'; script-src 'self' 'wasm-unsafe-eval' https://mc.yandex.ru; style-src 'self'; img-src 'self' data: https: https://mc.yandex.ru; " +
		"connect-src 'self'; font-src 'self'; media-src 'self' blob:; frame-src 'self' blob: https://mc.yandex.ru; frame-ancestors 'self'; " +
		"form-action 'self' https://id.grey.one; base-uri 'none'; object-src 'none'"
	if got := c.String(); got != want {
		t.Fatalf("\n%s\n%s", got, want)
	}
	// a source cannot end its directive or start another
	if got := (CSP{Img: []string{"x; script-src *"}, NoDataImages: true}).String(); got != (CSP{NoDataImages: true}).String() {
		t.Fatal(got)
	}
	// closed directives, no frame-ancestors
	if got, want := (CSP{Connect: []string{"'none'"}, FormAction: []string{"'none'"}, Frameable: true}).String(),
		"default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'none'; font-src 'self'; form-action 'none'; base-uri 'none'; object-src 'none'"; got != want {
		t.Fatalf("\n%s\n%s", got, want)
	}
}
