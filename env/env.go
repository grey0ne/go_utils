// Package env reads service settings from environment variables, with the conventions of the
// deploy module (github.com/grey0ne/deploy): PROJECT_NAME, PROJECT_DOMAIN, DATABASE_*.
package env

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// String returns the trimmed value of key, def when it is unset or blank.
func String(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

func Bool(key string, def bool) (bool, error) {
	v := String(key, "")
	if v == "" {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def, fmt.Errorf("%s: %q is not a boolean", key, v)
	}
	return b, nil
}

// Int reads an integer within [lo, hi].
func Int(key string, def, lo, hi int) (int, error) {
	v := String(key, "")
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		return def, fmt.Errorf("%s: %q is not a number from %d to %d", key, v, lo, hi)
	}
	return n, nil
}

// Duration reads a positive Go duration ("1h", "720h").
func Duration(key string, def time.Duration) (time.Duration, error) {
	v := String(key, "")
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return def, fmt.Errorf("%s: invalid duration %q (e.g. 1h, 720h)", key, v)
	}
	return d, nil
}

// List splits a comma-separated value, trimming and dropping empty items.
func List(key string) []string {
	var out []string
	for _, s := range strings.Split(String(key, ""), ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// DatabaseURL is DATABASE_URL, or a URL built from DATABASE_HOST, _PORT (5432), _USER,
// _PASSWORD, _NAME (default: PROJECT_NAME) and _SSLMODE (default "require": production
// databases are remote; dev sets "disable").
func DatabaseURL() (string, error) {
	if u := String("DATABASE_URL", ""); u != "" {
		return u, nil
	}
	host := String("DATABASE_HOST", "")
	name := String("DATABASE_NAME", String("PROJECT_NAME", ""))
	if host == "" || name == "" {
		return "", errors.New("DATABASE_URL or DATABASE_HOST/DATABASE_USER/DATABASE_PASSWORD/DATABASE_NAME must be set")
	}
	u := url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(String("DATABASE_USER", name), os.Getenv("DATABASE_PASSWORD")),
		Host:   host + ":" + String("DATABASE_PORT", "5432"),
		Path:   "/" + name,
	}
	q := url.Values{}
	q.Set("sslmode", String("DATABASE_SSLMODE", "require"))
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// PublicURL is the public base URL of the service without a trailing slash: the value of key
// (e.g. PUBLIC_URL), else https://$PROJECT_DOMAIN.
func PublicURL(key string) (string, error) {
	u := strings.TrimRight(String(key, ""), "/")
	if u == "" {
		if domain := String("PROJECT_DOMAIN", ""); domain != "" {
			u = "https://" + domain
		}
	}
	if !ValidURL(u) {
		return "", fmt.Errorf("%s (or PROJECT_DOMAIN) must be set to the public URL, e.g. https://example.grey.one", key)
	}
	return u, nil
}

// ValidURL: an absolute http(s) URL with a host.
func ValidURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Host != "" && (u.Scheme == "https" || u.Scheme == "http")
}

// IsLocal: the URL's host is localhost, a loopback address or *.local / *.localhost (dev only
// features check it).
func IsLocal(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	h := u.Hostname()
	return h == "localhost" || h == "127.0.0.1" || h == "::1" ||
		strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".localhost")
}
