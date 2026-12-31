package appauth

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/grey0ne/go_utils/apitoken"
	"github.com/grey0ne/go_utils/db"
	"github.com/grey0ne/go_utils/httpx"
)

// The device flow (OAuth 2.0 Device Authorization Grant, RFC 8628): the sign-in of a device without
// a keyboard or a browser of its own — a TV, a console, a game shell driven by a controller. The
// device shows a short code and a QR of the project's page; the user confirms it on their phone,
// signed in to the site as on any page; the device gets a device token of apitoken (the same
// tokens as the app's: Require, LogoutHandler, Devices).
//
//  1. The device posts {"device": <its name>} to DeviceStartHandler and gets {device_code,
//     user_code ("KQ7M-3XHP"), verification_uri, verification_uri_complete (with the code: the
//     QR), expires_in, interval}.
//  2. The project's page (Options.VerificationURI) requires its session; with ?code= (the QR)
//     or a code typed into its form it calls LookupDevice to show which device asks, and on the
//     user's confirmation (a POST: never on the GET of the QR, against a code sent by someone
//     else) ApproveDevice (or DenyDevice).
//  3. The device posts {"device_code"} to DeviceTokenHandler every interval seconds:
//     400 {"error": "authorization_pending" | "slow_down" | "access_denied" | "expired_token" |
//     "invalid_grant"} until 200 {"token", "user"}.
//
// The device code is a secret of the device (32 random bytes, stored as its SHA-256); the user
// code is short (8 characters of an alphabet without look-alikes or vowels: 27^8 ≈ 2.8·10^11),
// lives Options.DeviceCodeTTL (default 10 minutes), is approved once and by one user; a user who
// types wrong codes is stopped after Options.CodeAttempts (default 10 in 10 minutes).
//
// The table of the project (the owner column as in app_codes):
//
//	CREATE TABLE device_codes (
//	    device_code_hash bytea PRIMARY KEY,
//	    user_code_hash   bytea NOT NULL UNIQUE,
//	    device           text NOT NULL,
//	    user_id          bigint REFERENCES users (id) ON DELETE CASCADE, -- the approver
//	    denied           boolean NOT NULL DEFAULT false,
//	    poll_interval    integer NOT NULL,        -- seconds; slow_down adds 5
//	    last_polled_at   timestamptz,
//	    expires_at       timestamptz NOT NULL
//	);
//	CREATE INDEX device_codes_expires_at_idx ON device_codes (expires_at);
//
// DeleteExpiredDeviceCodes is for the project's cleanup task.

var (
	// ErrUnknownCode: no pending device has this user code (mistyped, expired, already approved
	// or denied).
	ErrUnknownCode = errors.New("appauth: unknown, expired or used device code")
	// ErrTooManyAttempts: the user typed too many unknown codes; they wait.
	ErrTooManyAttempts = errors.New("appauth: too many wrong device codes, try again later")
)

// userAlphabet: the characters of a user code — no vowels (no words), no 0/O, 1/I/L look-alikes (27).
const userAlphabet = "BCDFGHJKMNPQRSTVWXZ23456789"

// UserCodeLength is the number of characters of a user code (shown as two groups of four).
const UserCodeLength = 8

// lookalikes: what a user may type for a character of a code — lowercase, Cyrillic letters of
// the same shape (a Russian keyboard layout), O for 0 and so on.
var lookalikes = map[rune]rune{
	'В': 'B', 'С': 'C', 'Н': 'H', 'К': 'K', 'М': 'M', 'Р': 'P', 'Т': 'T', 'Х': 'X', 'З': '3',
	'в': 'B', 'с': 'C', 'н': 'H', 'к': 'K', 'м': 'M', 'р': 'P', 'т': 'T', 'х': 'X', 'з': '3',
}

// NormalizeUserCode is the code as stored: the characters of the alphabet in upper case, without
// separators and spaces, look-alikes mapped; "" when it is not a code at all.
func NormalizeUserCode(s string) string {
	var b strings.Builder
	for _, r := range s {
		if m, ok := lookalikes[r]; ok {
			r = m
		}
		if r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		switch {
		case strings.ContainsRune(userAlphabet, r):
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '\t':
		default:
			return ""
		}
	}
	if b.Len() != UserCodeLength {
		return ""
	}
	return b.String()
}

// FormatUserCode shows a normalized code as the device shows it: "KQ7M-3XHP".
func FormatUserCode(code string) string {
	if len(code) != UserCodeLength {
		return code
	}
	return code[:4] + "-" + code[4:]
}

func randomUserCode() string {
	b := make([]byte, UserCodeLength)
	out := make([]byte, UserCodeLength)
	for i := 0; i < UserCodeLength; {
		_, _ = rand.Read(b)
		for _, c := range b {
			// Rejection sampling: 27·9 = 243 values of a byte are uniform over the alphabet.
			if c < 243 && i < UserCodeLength {
				out[i] = userAlphabet[int(c)%len(userAlphabet)]
				i++
			}
		}
	}
	return string(out)
}

// DeviceStart is the answer of DeviceStartHandler (RFC 8628 3.2).
type DeviceStart struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

// PendingDevice is a device waiting for its user: shown on the confirmation page.
type PendingDevice struct {
	// UserCode as the device shows it ("KQ7M-3XHP").
	UserCode  string
	Device    string
	ExpiresAt time.Time
}

func (s *Service) deviceFlow() {
	if s.opts.VerificationURI == "" {
		panic("appauth: the device flow needs Options.VerificationURI")
	}
}

// StartDevice registers a device (its name: apitoken's rules, empty → DefaultDevice) and gives its
// codes. ErrBadRequest for a name that is too long.
func (s *Service) StartDevice(ctx context.Context, device string) (DeviceStart, error) {
	s.deviceFlow()
	device, err := apitoken.NormalizeName(device)
	if errors.Is(err, apitoken.ErrNameRequired) {
		device, err = s.opts.DefaultDevice, nil
	}
	if err != nil {
		return DeviceStart{}, ErrBadRequest
	}
	deviceCode := randomToken()
	for attempt := 0; ; attempt++ {
		user := randomUserCode()
		_, err := db.Exec(ctx, s.pool, "appauth.device_insert", `INSERT INTO `+s.opts.DeviceCodesTable+`
			(device_code_hash, user_code_hash, device, poll_interval, expires_at) VALUES ($1, $2, $3, $4, $5)`,
			hash(deviceCode), hash(user), device, int(s.opts.DevicePollInterval/time.Second), time.Now().Add(s.opts.DeviceCodeTTL))
		if db.Code(err) == db.UniqueViolation && attempt < 3 {
			continue // a user code of another pending device: draw again
		}
		if err != nil {
			return DeviceStart{}, err
		}
		shown := FormatUserCode(user)
		return DeviceStart{
			DeviceCode: deviceCode, UserCode: shown, VerificationURI: s.opts.VerificationURI,
			VerificationURIComplete: s.opts.VerificationURI + "?code=" + url.QueryEscape(shown),
			ExpiresIn:               int(s.opts.DeviceCodeTTL / time.Second), Interval: int(s.opts.DevicePollInterval / time.Second),
		}, nil
	}
}

// DeviceStartHandler is the device's POST of {"device": <name>} (an empty body: the default name):
// 200 DeviceStart; 400 {"error": "invalid_request"}.
func (s *Service) DeviceStartHandler() http.Handler {
	s.deviceFlow()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Device string `json:"device"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			httpx.JSONError(w, http.StatusBadRequest, "invalid_request", "a JSON object {\"device\": <name>} is expected")
			return
		}
		start, err := s.StartDevice(r.Context(), in.Device)
		if errors.Is(err, ErrBadRequest) {
			httpx.JSONError(w, http.StatusBadRequest, "invalid_request", "the device's name is longer than 100 characters")
			return
		}
		if err != nil {
			s.internal(w, "appauth: device start", err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		httpx.WriteJSON(w, http.StatusOK, start)
	})
}

// attempts counts the unknown codes a user typed (per instance: enough against guessing, as the
// space of codes is large and a code lives minutes).
type attempts struct {
	mu   sync.Mutex
	seen map[string][]time.Time
}

func (a *attempts) allow(owner string, limit int, window time.Duration) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	recent := a.seen[owner][:0]
	for _, t := range a.seen[owner] {
		if now.Sub(t) < window {
			recent = append(recent, t)
		}
	}
	a.seen[owner] = recent
	if len(recent) == 0 {
		delete(a.seen, owner)
	}
	return len(recent) < limit
}

func (a *attempts) fail(owner string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.seen[owner] = append(a.seen[owner], time.Now())
}

// LookupDevice finds the pending device of a user code for the owner's confirmation page:
// ErrUnknownCode (counted against the owner), ErrTooManyAttempts.
func (s *Service) LookupDevice(ctx context.Context, owner, userCode string) (PendingDevice, error) {
	if !s.tries.allow(owner, s.opts.CodeAttempts, s.opts.CodeAttemptsWindow) {
		return PendingDevice{}, ErrTooManyAttempts
	}
	code := NormalizeUserCode(userCode)
	if code == "" {
		s.tries.fail(owner)
		return PendingDevice{}, ErrUnknownCode
	}
	p := PendingDevice{UserCode: FormatUserCode(code)}
	err := db.QueryRow(ctx, s.pool, "appauth.device_lookup", `SELECT device, expires_at FROM `+s.opts.DeviceCodesTable+`
		WHERE user_code_hash = $1 AND `+s.opts.OwnerColumn+` IS NULL AND NOT denied AND expires_at > now()`, hash(code)).Scan(&p.Device, &p.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		s.tries.fail(owner)
		return PendingDevice{}, ErrUnknownCode
	}
	return p, err
}

// ApproveDevice gives the pending device of the code to the owner: its next poll gets the owner's
// device token. ErrUnknownCode when it is no longer pending (expired, approved, denied).
func (s *Service) ApproveDevice(ctx context.Context, owner, userCode string) (PendingDevice, error) {
	return s.decide(ctx, "appauth.device_approve", userCode, `SET `+s.opts.OwnerColumn+` = $2`, owner)
}

// DenyDevice refuses the pending device of the code: its next poll gets access_denied.
func (s *Service) DenyDevice(ctx context.Context, userCode string) (PendingDevice, error) {
	return s.decide(ctx, "appauth.device_deny", userCode, `SET denied = true`)
}

// decide changes a pending device (set: the SET clause, its parameters from $2).
func (s *Service) decide(ctx context.Context, name, userCode, set string, args ...any) (PendingDevice, error) {
	code := NormalizeUserCode(userCode)
	if code == "" {
		return PendingDevice{}, ErrUnknownCode
	}
	p := PendingDevice{UserCode: FormatUserCode(code)}
	err := db.QueryRow(ctx, s.pool, name, `UPDATE `+s.opts.DeviceCodesTable+` `+set+` WHERE user_code_hash = $1
		AND `+s.opts.OwnerColumn+` IS NULL AND NOT denied AND expires_at > now() RETURNING device, expires_at`,
		append([]any{hash(code)}, args...)...).Scan(&p.Device, &p.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return PendingDevice{}, ErrUnknownCode
	}
	return p, err
}

// The errors of a device's poll (RFC 8628 3.5) and their texts.
var pollMessages = map[string]string{
	"authorization_pending": "the user has not confirmed the code yet",
	"slow_down":             "polled too often: wait 5 seconds more between polls",
	"access_denied":         "the user refused the device",
	"expired_token":         "the code expired: start again",
	"invalid_grant":         "unknown or used device code",
}

// pollDevice answers one poll of a device: the token and its owner, or refused, one of the codes of
// pollMessages; err is a failure of the database.
func (s *Service) pollDevice(ctx context.Context, deviceCode string) (token, owner, refused string, err error) {
	h := hash(deviceCode)
	var (
		approver *string
		denied   bool
		interval int
		polled   *time.Time
		expires  time.Time
	)
	err = db.QueryRow(ctx, s.pool, "appauth.device_poll", `SELECT `+s.opts.OwnerColumn+`::text, denied, poll_interval, last_polled_at, expires_at
		FROM `+s.opts.DeviceCodesTable+` WHERE device_code_hash = $1`, h).Scan(&approver, &denied, &interval, &polled, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", "invalid_grant", nil
	}
	if err != nil {
		return "", "", "", err
	}
	drop := func() error {
		_, err := db.Exec(ctx, s.pool, "appauth.device_delete", `DELETE FROM `+s.opts.DeviceCodesTable+` WHERE device_code_hash = $1`, h)
		return err
	}
	switch {
	case approver != nil:
		// Only the poll that takes the row gets the token: a second one finds nothing.
		var device string
		err := db.QueryRow(ctx, s.pool, "appauth.device_take", `DELETE FROM `+s.opts.DeviceCodesTable+`
			WHERE device_code_hash = $1 AND `+s.opts.OwnerColumn+` IS NOT NULL RETURNING `+s.opts.OwnerColumn+`::text, device`, h).Scan(&owner, &device)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", "invalid_grant", nil
		}
		if err != nil {
			return "", "", "", err
		}
		token, _, err = s.devices.Create(ctx, owner, device)
		return token, owner, "", err
	case denied:
		return "", "", "access_denied", drop()
	case !expires.After(time.Now()):
		return "", "", "expired_token", drop()
	case polled != nil && time.Since(*polled) < time.Duration(interval)*time.Second:
		_, err := db.Exec(ctx, s.pool, "appauth.device_slow_down", `UPDATE `+s.opts.DeviceCodesTable+`
			SET poll_interval = poll_interval + 5, last_polled_at = now() WHERE device_code_hash = $1`, h)
		return "", "", "slow_down", err
	}
	_, err = db.Exec(ctx, s.pool, "appauth.device_polled", `UPDATE `+s.opts.DeviceCodesTable+` SET last_polled_at = now() WHERE device_code_hash = $1`, h)
	return "", "", "authorization_pending", err
}

// DeviceTokenHandler is the device's POST of {"device_code"}: 200 {"token", "user": user(owner)}
// (user may be nil); 400 {"error": "authorization_pending" | "slow_down" | "access_denied" |
// "expired_token" | "invalid_grant" | "invalid_request"}.
func (s *Service) DeviceTokenHandler(user func(ctx context.Context, owner string) (any, error)) http.Handler {
	s.deviceFlow()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			DeviceCode string `json:"device_code"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil || in.DeviceCode == "" {
			httpx.JSONError(w, http.StatusBadRequest, "invalid_request", "device_code is required")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		token, owner, refused, err := s.pollDevice(r.Context(), in.DeviceCode)
		if err != nil {
			s.internal(w, "appauth: device token", err)
			return
		}
		if refused != "" {
			httpx.JSONError(w, http.StatusBadRequest, refused, pollMessages[refused])
			return
		}
		out := map[string]any{"token": token}
		if user != nil {
			u, err := user(r.Context(), owner)
			if err != nil {
				s.internal(w, "appauth: the user of a token", err)
				return
			}
			out["user"] = u
		}
		s.opts.Log.Info("device signed in", "owner", owner)
		httpx.WriteJSON(w, http.StatusOK, out)
	})
}

// DeleteExpiredDeviceCodes removes the device codes past their expiry (a cleanup task).
func (s *Service) DeleteExpiredDeviceCodes(ctx context.Context) error {
	_, err := db.Exec(ctx, s.pool, "appauth.device_delete_expired", `DELETE FROM `+s.opts.DeviceCodesTable+` WHERE expires_at < now()`)
	return err
}
