package apix

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// ParseTime reads a moment of an input (the tools' and the API's convention for times): "" or "now" (now), RFC3339 ("2026-12-12T10:00:00Z"), a date
// ("2026-12-12", midnight UTC), unix seconds ("1797069600", fractions allowed) or an offset back
// from now ("-1h", "-30m", "-2d", "-1w"; also "now-1h").
func ParseTime(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	switch {
	case s == "" || s == "now":
		return now, nil
	case strings.HasPrefix(s, "now-"):
		s = s[len("now"):]
		fallthrough
	case strings.HasPrefix(s, "-"):
		d, err := ParseDuration(s[1:])
		if err != nil {
			return time.Time{}, fmt.Errorf("time %q: %w", s, err)
		}
		return now.Add(-d), nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		sec, frac := math.Modf(f)
		return time.Unix(int64(sec), int64(math.Round(frac*1e9))).UTC(), nil
	}
	return time.Time{}, fmt.Errorf("time %q: use RFC3339 (2026-12-12T10:00:00Z), a date, unix seconds or an offset like -1h", s)
}

// ParseDuration: a Go duration ("90s", "1h30m") or a whole number of days or weeks ("2d", "1w"),
// or plain seconds ("60").
func ParseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if n, ok := strings.CutSuffix(s, "d"); ok {
		if v, err := strconv.Atoi(n); err == nil && v >= 0 {
			return time.Duration(v) * 24 * time.Hour, nil
		}
	}
	if n, ok := strings.CutSuffix(s, "w"); ok {
		if v, err := strconv.Atoi(n); err == nil && v >= 0 {
			return time.Duration(v) * 7 * 24 * time.Hour, nil
		}
	}
	if v, err := strconv.ParseFloat(s, 64); err == nil && v >= 0 && !math.IsInf(v, 0) {
		return time.Duration(v * float64(time.Second)), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("duration %q: use 30s, 5m, 1h, 2d or 1w", s)
	}
	return d, nil
}

// Limit is the page size of a list: n, or def when n ≤ 0, at most max.
func Limit(n, def, max int) int {
	if n <= 0 {
		n = def
	}
	return min(n, max)
}
