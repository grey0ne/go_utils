package appauth

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"
)

func (f *fixture) start(device string) DeviceStart {
	f.t.Helper()
	st, out := f.call("POST", "/api/device/start", "", `{"device": "`+device+`"}`)
	if st != 200 {
		f.t.Fatalf("start: %d %v", st, out)
	}
	d := DeviceStart{DeviceCode: out["device_code"].(string), UserCode: out["user_code"].(string),
		VerificationURI: out["verification_uri"].(string), VerificationURIComplete: out["verification_uri_complete"].(string),
		ExpiresIn: int(out["expires_in"].(float64)), Interval: int(out["interval"].(float64))}
	return d
}

func (f *fixture) poll(deviceCode string) (int, map[string]any) {
	f.t.Helper()
	return f.call("POST", "/api/device/token", "", `{"device_code": "`+deviceCode+`"}`)
}

// pollAgain: a poll after the interval (the previous poll moved back in time).
func (f *fixture) pollAgain(deviceCode string) (int, map[string]any) {
	f.t.Helper()
	if _, err := f.s.pool.Exec(context.Background(), `UPDATE device_codes SET last_polled_at = now() - interval '1 hour'`); err != nil {
		f.t.Fatal(err)
	}
	return f.poll(deviceCode)
}

func TestDeviceFlow(t *testing.T) {
	f := newFixture(t, Options{})
	ctx := context.Background()
	d := f.start("Mac Studio · Grey Launcher")
	if NormalizeUserCode(d.UserCode) == "" || len(d.UserCode) != 9 || d.UserCode[4] != '-' {
		t.Fatalf("user code %q", d.UserCode)
	}
	if d.VerificationURI != "https://app.test/link" || d.VerificationURIComplete != d.VerificationURI+"?code="+url.QueryEscape(d.UserCode) ||
		d.ExpiresIn != 600 || d.Interval != 5 || len(d.DeviceCode) < 40 {
		t.Fatalf("start: %+v", d)
	}
	if st, out := f.poll(d.DeviceCode); st != 400 || out["error"] != "authorization_pending" {
		t.Fatalf("pending: %d %v", st, out)
	}
	// Too soon: slow down, and the interval grows by 5 seconds.
	if st, out := f.poll(d.DeviceCode); st != 400 || out["error"] != "slow_down" {
		t.Fatalf("slow down: %d %v", st, out)
	}
	var interval int
	_ = f.s.pool.QueryRow(ctx, `SELECT poll_interval FROM device_codes`).Scan(&interval)
	if interval != 10 {
		t.Fatalf("interval after slow_down: %d", interval)
	}

	// The user types it on a Russian layout, in lower case, without the dash.
	typed := strings.ToLower(strings.ReplaceAll(d.UserCode, "-", " "))
	typed = strings.NewReplacer("c", "с", "p", "р", "x", "х").Replace(typed)
	p, err := f.s.LookupDevice(ctx, "1", typed)
	if err != nil || p.Device != "Mac Studio · Grey Launcher" || p.UserCode != d.UserCode {
		t.Fatalf("lookup %q: %+v %v", typed, p, err)
	}
	if _, err := f.s.ApproveDevice(ctx, "1", typed); err != nil {
		t.Fatal(err)
	}
	// Approved once, by one user.
	if _, err := f.s.ApproveDevice(ctx, "2", d.UserCode); !errors.Is(err, ErrUnknownCode) {
		t.Fatalf("approve again: %v", err)
	}
	if _, err := f.s.LookupDevice(ctx, "2", d.UserCode); !errors.Is(err, ErrUnknownCode) {
		t.Fatalf("lookup of an approved code: %v", err)
	}

	st, out := f.poll(d.DeviceCode) // at once: an approved device is not slowed down
	token, _ := out["token"].(string)
	if st != 200 || !strings.HasPrefix(token, "test_") || out["user"].(map[string]any)["id"] != "1" {
		t.Fatalf("token: %d %v", st, out)
	}
	if st, out := f.poll(d.DeviceCode); st != 400 || out["error"] != "invalid_grant" {
		t.Fatalf("a second token: %d %v", st, out)
	}
	if st, out := f.call("GET", "/api/me", token, ""); st != 200 || out["body"] != "1" {
		t.Fatalf("me: %d %v", st, out)
	}
	list, _ := f.s.Devices().List(ctx, "1")
	if len(list) != 1 || list[0].Name != "Mac Studio · Grey Launcher" {
		t.Fatalf("devices: %+v", list)
	}
}

func TestDeviceRefusals(t *testing.T) {
	f := newFixture(t, Options{DefaultDevice: "Shell"})
	ctx := context.Background()

	// Denied: the device hears it once.
	d := f.start("")
	if p, err := f.s.DenyDevice(ctx, d.UserCode); err != nil || p.Device != "Shell" {
		t.Fatalf("deny: %+v %v", p, err)
	}
	if _, err := f.s.ApproveDevice(ctx, "1", d.UserCode); !errors.Is(err, ErrUnknownCode) {
		t.Fatalf("approve after deny: %v", err)
	}
	if st, out := f.poll(d.DeviceCode); st != 400 || out["error"] != "access_denied" {
		t.Fatalf("denied: %d %v", st, out)
	}
	if st, out := f.poll(d.DeviceCode); st != 400 || out["error"] != "invalid_grant" {
		t.Fatalf("after denied: %d %v", st, out)
	}

	// Expired: not found by the user, expired_token for the device.
	d = f.start("TV")
	if _, err := f.s.pool.Exec(ctx, `UPDATE device_codes SET expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.LookupDevice(ctx, "1", d.UserCode); !errors.Is(err, ErrUnknownCode) {
		t.Fatalf("lookup expired: %v", err)
	}
	if _, err := f.s.ApproveDevice(ctx, "1", d.UserCode); !errors.Is(err, ErrUnknownCode) {
		t.Fatalf("approve expired: %v", err)
	}
	if st, out := f.pollAgain(d.DeviceCode); st != 400 || out["error"] != "expired_token" {
		t.Fatalf("expired: %d %v", st, out)
	}

	// The user code is no device code; an unknown device code; malformed polls and starts.
	d = f.start("TV")
	for _, code := range []string{d.UserCode, NormalizeUserCode(d.UserCode), randomToken()} {
		if st, out := f.poll(code); st != 400 || out["error"] != "invalid_grant" {
			t.Fatalf("poll with %q: %d %v", code, st, out)
		}
	}
	for _, body := range []string{"", "{", `{}`, `{"device_code": 5}`} {
		if st, out := f.call("POST", "/api/device/token", "", body); st != 400 || out["error"] != "invalid_request" {
			t.Fatalf("poll %q: %d %v", body, st, out)
		}
	}
	if st, out := f.call("POST", "/api/device/start", "", `{"device": "`+strings.Repeat("я", 101)+`"}`); st != 400 || out["error"] != "invalid_request" {
		t.Fatalf("long name: %d %v", st, out)
	}
	if st, _ := f.call("POST", "/api/device/start", "", "{"); st != 400 {
		t.Fatalf("broken start: %d", st)
	}
	if st, out := f.call("POST", "/api/device/start", "", ""); st != 200 || out["user_code"] == nil {
		t.Fatalf("start without a body: %d %v", st, out)
	}

	if err := f.s.DeleteExpiredDeviceCodes(ctx); err != nil {
		t.Fatal(err)
	}
	var left int
	_ = f.s.pool.QueryRow(ctx, `SELECT count(*) FROM device_codes WHERE expires_at < now()`).Scan(&left)
	if left != 0 {
		t.Fatalf("expired codes left: %d", left)
	}
}

// Guessing codes: a user who types too many unknown ones is stopped, also for a real code; others
// are not.
func TestDeviceCodeAttempts(t *testing.T) {
	f := newFixture(t, Options{CodeAttempts: 3, CodeAttemptsWindow: time.Hour})
	ctx := context.Background()
	d := f.start("TV")
	for _, wrong := range []string{"BBBB-BBBB", "nonsense", "CCCC-CCCC"} {
		if _, err := f.s.LookupDevice(ctx, "1", wrong); !errors.Is(err, ErrUnknownCode) {
			t.Fatalf("wrong %q: %v", wrong, err)
		}
	}
	if _, err := f.s.LookupDevice(ctx, "1", d.UserCode); !errors.Is(err, ErrTooManyAttempts) {
		t.Fatalf("after the attempts: %v", err)
	}
	if _, err := f.s.LookupDevice(ctx, "2", d.UserCode); err != nil {
		t.Fatalf("another user: %v", err)
	}
}

func TestUserCodes(t *testing.T) {
	for in, want := range map[string]string{
		"KQ7M-3XHP": "KQ7M3XHP", "kq7m 3xhp": "KQ7M3XHP", " К Q 7 М-З Х Н Р ": "KQ7M3XHP",
		"KQ7M-3XH": "", "KQ7M-3XHPP": "", "KQ0M-3XHP": "", "KQ7M_3XHP": "", "AQ7M-3XHP": "", "": "",
	} {
		if got := NormalizeUserCode(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	seen := map[byte]bool{}
	for range 2000 {
		c := randomUserCode()
		if NormalizeUserCode(c) != c {
			t.Fatalf("random code %q is not a code", c)
		}
		for i := range len(c) {
			seen[c[i]] = true
		}
	}
	if len(seen) != len(userAlphabet) {
		t.Fatalf("characters used: %d of %d", len(seen), len(userAlphabet))
	}
	if FormatUserCode("KQ7M3XHP") != "KQ7M-3XHP" {
		t.Fatal(FormatUserCode("KQ7M3XHP"))
	}
}

// A project of the device flow only: no app scheme; Connect is a programming error there.
func TestDeviceOnly(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("New without a scheme and without a verification URI must panic")
		}
	}()
	_ = New(nil, Options{Prefix: "x_", VerificationURI: "https://a.test/link"})
	_ = New(nil, Options{Prefix: "x_"})
}
