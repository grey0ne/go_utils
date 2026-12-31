// Package appauth is the sign-in of a project's own native app (an iOS app): the app gets a device
// token of go_utils apitoken through the project's site, where the user signs in as on any page.
// A device without a keyboard or a browser (a TV, a console, a game shell under a controller) gets
// the same token by the device flow of device.go (RFC 8628: a short code and a QR, confirmed on
// the phone).
//
// The flow (the app is the project's own: no consent screen):
//
//  1. The app makes a PKCE verifier and opens <site>/app/connect?challenge=<S256 of the
//     verifier>&device=<the device's name> in a browser session of the system
//     (ASWebAuthenticationSession), whose shared cookies keep the user signed in to the site.
//  2. The project's handler of that page requires its session (an anonymous visitor goes through
//     the project's sign-in and comes back) and calls Connect with the user: it stores a one-time
//     code (its SHA-256, the challenge, the device, a short expiry) and redirects to
//     <scheme>://auth?code=<code>, which the system hands to the app.
//  3. The app posts {code, verifier} to TokenHandler: the code works once and only with the
//     verifier of its challenge; the answer is {"token": …, "user": …} (the project's view of the
//     user). The token is the bearer of the app's API (Require); LogoutHandler revokes it; the user
//     sees and revokes the devices on the site (Devices: apitoken's List and Revoke).
//
// The tables belong to the project (its migration, its foreign keys to its users; the owner column
// may be of any type with a text form):
//
//	CREATE TABLE device_tokens (            -- apitoken's table
//	    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
//	    user_id      bigint NOT NULL REFERENCES users (id) ON DELETE CASCADE,
//	    name         text NOT NULL CHECK (name <> '' AND length(name) <= 100),
//	    token_hash   bytea NOT NULL UNIQUE,
//	    created_at   timestamptz NOT NULL DEFAULT now(),
//	    last_used_at timestamptz
//	);
//	CREATE INDEX device_tokens_user_idx ON device_tokens (user_id);
//	CREATE TABLE app_codes (
//	    code_hash  bytea PRIMARY KEY,
//	    user_id    bigint NOT NULL REFERENCES users (id) ON DELETE CASCADE,
//	    challenge  text NOT NULL,
//	    device     text NOT NULL,
//	    expires_at timestamptz NOT NULL
//	);
//	CREATE INDEX app_codes_expires_at_idx ON app_codes (expires_at);
//
// DeleteExpiredCodes is for the project's cleanup task (tasks.Every).
package appauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/grey0ne/go_utils/apitoken"
	"github.com/grey0ne/go_utils/db"
	"github.com/grey0ne/go_utils/greyid"
	"github.com/grey0ne/go_utils/httpx"
)

var (
	// ErrBadRequest: the app's link has no valid challenge or a device name that is too long.
	ErrBadRequest = errors.New("appauth: a challenge (S256, base64url) and a device name of at most 100 characters are required")
	// ErrInvalidGrant: the code is unknown, used or expired, or the verifier is not its challenge's.
	ErrInvalidGrant = errors.New("appauth: unknown, used or expired code, or a wrong verifier")
)

// Options of a Service.
type Options struct {
	// Prefix of the device tokens, e.g. "terra_" (required).
	Prefix string
	// Scheme of the app's URL, e.g. "terratracker" (required by Connect; a project with the device
	// flow only leaves it empty): the redirect of the sign-in is <Scheme>://auth?code=….
	Scheme string
	// TokensTable, CodesTable, OwnerColumn: default "device_tokens", "app_codes", "user_id".
	TokensTable string
	CodesTable  string
	OwnerColumn string
	// CodeTTL: how long a code waits for the app (default 5 minutes: the app exchanges it at once).
	CodeTTL time.Duration
	// DefaultDevice: the name of a device the app did not name (default "Device").
	DefaultDevice string
	// Log: the errors of the handlers (default slog.Default()).
	Log *slog.Logger

	// The device flow (device.go), for a project that uses it:
	// VerificationURI: the project's confirmation page, e.g. "https://launcher.grey.one/link"
	// (required by the device flow's handlers).
	VerificationURI string
	// DeviceCodesTable: default "device_codes".
	DeviceCodesTable string
	// DeviceCodeTTL: how long a device waits for its user (default 10 minutes).
	DeviceCodeTTL time.Duration
	// DevicePollInterval: the device's first interval between polls (default 5 seconds).
	DevicePollInterval time.Duration
	// CodeAttempts in CodeAttemptsWindow: the unknown user codes a user may type (default 10 in
	// 10 minutes).
	CodeAttempts       int
	CodeAttemptsWindow time.Duration
}

// Service is the sign-in of the app and its device tokens.
type Service struct {
	pool    *pgxpool.Pool
	opts    Options
	devices *apitoken.Store
	tries   attempts
}

var (
	identifier  = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)
	scheme      = regexp.MustCompile(`^[a-z][a-z0-9+.-]*$`)
	challengeRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
)

// New returns the service; it panics on bad options (a programming error).
func New(pool *pgxpool.Pool, opts Options) *Service {
	if opts.TokensTable == "" {
		opts.TokensTable = "device_tokens"
	}
	if opts.CodesTable == "" {
		opts.CodesTable = "app_codes"
	}
	if opts.OwnerColumn == "" {
		opts.OwnerColumn = "user_id"
	}
	if opts.CodeTTL <= 0 {
		opts.CodeTTL = 5 * time.Minute
	}
	if opts.DefaultDevice == "" {
		opts.DefaultDevice = "Device"
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.DeviceCodesTable == "" {
		opts.DeviceCodesTable = "device_codes"
	}
	if opts.DeviceCodeTTL <= 0 {
		opts.DeviceCodeTTL = 10 * time.Minute
	}
	if opts.DevicePollInterval < time.Second {
		opts.DevicePollInterval = 5 * time.Second
	}
	if opts.CodeAttempts <= 0 {
		opts.CodeAttempts = 10
	}
	if opts.CodeAttemptsWindow <= 0 {
		opts.CodeAttemptsWindow = 10 * time.Minute
	}
	// A project with the device flow only has no app scheme (Connect is not used).
	if (opts.Scheme == "" && opts.VerificationURI == "") || (opts.Scheme != "" && (!scheme.MatchString(opts.Scheme) || opts.Scheme == "http" || opts.Scheme == "https")) ||
		!identifier.MatchString(opts.CodesTable) || !identifier.MatchString(opts.DeviceCodesTable) || !identifier.MatchString(opts.OwnerColumn) {
		panic("appauth: an app scheme of its own (or the device flow's VerificationURI) and plain table and column names are required")
	}
	return &Service{pool: pool, opts: opts, tries: attempts{seen: map[string][]time.Time{}}, devices: apitoken.New(pool, apitoken.Options{
		Prefix: opts.Prefix, Table: opts.TokensTable, OwnerColumn: opts.OwnerColumn})}
}

// Devices are the device tokens (apitoken): List and Revoke for the user's page of devices.
func (s *Service) Devices() *apitoken.Store { return s.devices }

// Connect gives the signed-in owner's one-time code to the app: the redirect to
// <Scheme>://auth?code=…. The challenge and the device's name come from the query; ErrBadRequest
// (nothing written: the project shows its error page) when they are not valid.
func (s *Service) Connect(w http.ResponseWriter, r *http.Request, owner string) error {
	if s.opts.Scheme == "" {
		panic("appauth: Connect needs Options.Scheme")
	}
	q := r.URL.Query()
	challenge := q.Get("challenge")
	device, err := apitoken.NormalizeName(q.Get("device"))
	if errors.Is(err, apitoken.ErrNameRequired) {
		device, err = s.opts.DefaultDevice, nil
	}
	if err != nil || !challengeRe.MatchString(challenge) {
		return ErrBadRequest
	}
	code := randomToken()
	if _, err := db.Exec(r.Context(), s.pool, "appauth.code_insert", `INSERT INTO `+s.opts.CodesTable+`
		(code_hash, `+s.opts.OwnerColumn+`, challenge, device, expires_at) VALUES ($1, $2, $3, $4, $5)`,
		hash(code), owner, challenge, device, time.Now().Add(s.opts.CodeTTL)); err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, s.opts.Scheme+"://auth?code="+url.QueryEscape(code), http.StatusFound)
	return nil
}

// Exchange spends the code (a code works once, also when the verifier is wrong) and issues the
// device token of its owner.
func (s *Service) Exchange(ctx context.Context, code, verifier string) (token, owner string, err error) {
	var challenge, device string
	var expires time.Time
	err = db.QueryRow(ctx, s.pool, "appauth.code_take", `DELETE FROM `+s.opts.CodesTable+` WHERE code_hash = $1
		RETURNING `+s.opts.OwnerColumn+`::text, challenge, device, expires_at`, hash(code)).Scan(&owner, &challenge, &device, &expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", ErrInvalidGrant
	}
	if err != nil {
		return "", "", err
	}
	if !expires.After(time.Now()) || subtle.ConstantTimeCompare([]byte(greyid.CodeChallenge(verifier)), []byte(challenge)) != 1 {
		return "", "", ErrInvalidGrant
	}
	token, _, err = s.devices.Create(ctx, owner, device)
	return token, owner, err
}

// TokenHandler is the app's POST of {"code", "verifier"}: {"token": …, "user": user(owner)}
// (user may be nil: no "user"); 400 {"error": "invalid_request" | "invalid_grant"}.
func (s *Service) TokenHandler(user func(ctx context.Context, owner string) (any, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Code     string `json:"code"`
			Verifier string `json:"verifier"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil || in.Code == "" || in.Verifier == "" {
			httpx.JSONError(w, http.StatusBadRequest, "invalid_request", "code and verifier are required")
			return
		}
		token, owner, err := s.Exchange(r.Context(), in.Code, in.Verifier)
		if errors.Is(err, ErrInvalidGrant) {
			httpx.JSONError(w, http.StatusBadRequest, "invalid_grant", "unknown, used or expired code, or a wrong verifier")
			return
		}
		if err != nil {
			s.internal(w, "appauth: token", err)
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
		s.opts.Log.Info("app signed in", "owner", owner)
		httpx.WriteJSON(w, http.StatusOK, out)
	})
}

// Require is the middleware of the app's API: the owner of the bearer device token in the context
// (apitoken.OwnerFrom); 401 {"error": "unauthorized"} without a known token: the app signs in again.
func (s *Service) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		owner, err := s.devices.Owner(r.Context(), apitoken.Bearer(r))
		if errors.Is(err, apitoken.ErrNotFound) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="app"`)
			httpx.JSONError(w, http.StatusUnauthorized, "unauthorized", "unknown or revoked device token: sign in again")
			return
		}
		if err != nil {
			s.internal(w, "appauth: lookup", err)
			return
		}
		next.ServeHTTP(w, r.WithContext(apitoken.WithOwner(r.Context(), owner)))
	})
}

// LogoutHandler revokes the bearer's own token (204; also for an unknown one: it is gone).
func (s *Service) LogoutHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := apitoken.Bearer(r)
		if token != "" {
			if _, err := db.Exec(r.Context(), s.pool, "appauth.token_delete", `DELETE FROM `+s.opts.TokensTable+` WHERE token_hash = $1`,
				apitoken.Hash(token)); err != nil {
				s.internal(w, "appauth: logout", err)
				return
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// DeleteExpiredCodes removes the codes never exchanged (a cleanup task).
func (s *Service) DeleteExpiredCodes(ctx context.Context) error {
	_, err := db.Exec(ctx, s.pool, "appauth.code_delete_expired", `DELETE FROM `+s.opts.CodesTable+` WHERE expires_at < now()`)
	return err
}

func (s *Service) internal(w http.ResponseWriter, msg string, err error) {
	s.opts.Log.Error(msg, "err", err)
	httpx.JSONError(w, http.StatusInternalServerError, "internal", "Internal Server Error")
}

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func hash(code string) []byte {
	sum := sha256.Sum256([]byte(code))
	return sum[:]
}
