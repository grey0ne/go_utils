package env

import (
	"testing"
	"time"
)

func TestDatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("PROJECT_NAME", "money")
	t.Setenv("DATABASE_HOST", "money-postgres")
	t.Setenv("DATABASE_PASSWORD", "p@ss word")
	t.Setenv("DATABASE_SSLMODE", "")
	got, err := DatabaseURL()
	if want := "postgres://money:p%40ss%20word@money-postgres:5432/money?sslmode=require"; err != nil || got != want {
		t.Fatalf("DatabaseURL() = %q, %v; want %q", got, err, want)
	}
	t.Setenv("DATABASE_URL", "postgres://x")
	if got, _ := DatabaseURL(); got != "postgres://x" {
		t.Fatalf("DATABASE_URL wins: %q", got)
	}
	t.Setenv("DATABASE_URL", "")
	t.Setenv("DATABASE_HOST", "")
	if _, err := DatabaseURL(); err == nil {
		t.Fatal("no host: no error")
	}
}

func TestPublicURL(t *testing.T) {
	t.Setenv("PUBLIC_URL", "")
	t.Setenv("PROJECT_DOMAIN", "money.grey.one")
	if u, err := PublicURL("PUBLIC_URL"); err != nil || u != "https://money.grey.one" {
		t.Fatalf("from domain: %q %v", u, err)
	}
	t.Setenv("PUBLIC_URL", "http://localhost:8080/")
	if u, _ := PublicURL("PUBLIC_URL"); u != "http://localhost:8080" || !IsLocal(u) {
		t.Fatalf("explicit: %q", u)
	}
	t.Setenv("PUBLIC_URL", "")
	t.Setenv("PROJECT_DOMAIN", "")
	if _, err := PublicURL("PUBLIC_URL"); err == nil {
		t.Fatal("unset: no error")
	}
}

func TestValues(t *testing.T) {
	t.Setenv("X_DUR", "90m")
	t.Setenv("X_BAD", "soon")
	t.Setenv("X_INT", "7")
	t.Setenv("X_LIST", " a@x , ,b@x ")
	if d, err := Duration("X_DUR", time.Hour); err != nil || d != 90*time.Minute {
		t.Fatal(d, err)
	}
	if d, err := Duration("X_BAD", time.Hour); err == nil || d != time.Hour {
		t.Fatal(d, err)
	}
	if n, err := Int("X_INT", 3, 1, 5); err == nil || n != 3 {
		t.Fatal("out of range accepted", n)
	}
	if l := List("X_LIST"); len(l) != 2 || l[1] != "b@x" {
		t.Fatal(l)
	}
	if b, err := Bool("X_UNSET", true); err != nil || !b {
		t.Fatal(b, err)
	}
}
