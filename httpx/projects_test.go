package httpx

import (
	"reflect"
	"testing"
)

func TestParseProjects(t *testing.T) {
	got, err := ParseProjects(" Почта|https://mail.grey.one/ , Money|https://money.grey.one,", "https://money.grey.one")
	want := []Project{
		{Name: "Почта", URL: "https://mail.grey.one", Icon: "https://mail.grey.one/static/favicon.svg"},
		{Name: "Money", URL: "https://money.grey.one", Icon: "https://money.grey.one/static/favicon.svg", Current: true},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := ParseProjects("", "https://x"); err != nil || got != nil {
		t.Fatalf("empty: %+v %v", got, err)
	}
	for _, bad := range []string{"Money", "|https://x", "X|javascript:alert(1)", "X|ftp://x", "X|https://"} {
		if _, err := ParseProjects(bad, ""); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
