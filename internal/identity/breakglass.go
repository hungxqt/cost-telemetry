package identity

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 TOTP uses HMAC-SHA1; authenticator apps expect it
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/argon2"

	"github.com/hungxqt/cost-telemetry/internal/audit"
	"github.com/hungxqt/cost-telemetry/internal/db"
	"github.com/hungxqt/cost-telemetry/internal/db/dbgen"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// Break-glass access (ADR-0008, F18): when the identity provider is down, an
// operator issues time-limited local credentials, a random password and a
// TOTP secret, for one user. Every issue and every use is audited and raises
// the breakglass_used alarm. Five failures lock the credential for 15 minutes.

// Break-glass errors.
var (
	ErrBreakglassDenied = errors.New("identity: break-glass sign-in refused")
	ErrBreakglassLocked = errors.New("identity: break-glass credential is temporarily locked")
)

const (
	breakglassMaxFailures = 5
	breakglassLock        = 15 * time.Minute
	// MaxBreakglassValidity bounds how long issued credentials work.
	MaxBreakglassValidity = 24 * time.Hour
	// BreakglassSessionMaxAge bounds a break-glass session.
	BreakglassSessionMaxAge = time.Hour
	totpPeriod              = 30
)

// Argon2id parameters (OWASP minimum: 19 MiB, 2 passes, 1 lane).
const (
	argonMemoryKiB = 19 * 1024
	argonTime      = 2
	argonThreads   = 1
	argonKeyLen    = 32
)

// verifySlots limits concurrent Argon2id verifications, so a burst of
// sign-in attempts cannot exhaust the API's memory.
var verifySlots = make(chan struct{}, 2)

// BreakglassCredentials are shown to the operator once.
type BreakglassCredentials struct {
	Email     string    `json:"email"`
	Password  string    `json:"password"`
	TOTPURI   string    `json:"totp_uri"`
	ExpiresAt time.Time `json:"expires_at"`
}

// IssueBreakglass creates (or finds) the user with email, grants roles without
// approval and stores new credentials valid for validity. It is an operator
// command; the caller must deliver the credentials securely.
func IssueBreakglass(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID, operator, email, name string,
	roles []string, validity time.Duration) (BreakglassCredentials, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if !emailPattern.MatchString(email) {
		return BreakglassCredentials{}, fmt.Errorf("%w: e-mail", ErrInvalid)
	}
	if validity <= 0 || validity > MaxBreakglassValidity {
		return BreakglassCredentials{}, fmt.Errorf("%w: validity must be in (0, %s]", ErrInvalid, MaxBreakglassValidity)
	}
	if len(roles) == 0 {
		return BreakglassCredentials{}, fmt.Errorf("%w: at least one role", ErrInvalid)
	}
	for _, r := range roles {
		if _, err := rbac.ParseRole(r); err != nil {
			return BreakglassCredentials{}, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
	}
	password := randomString(18)
	hash, err := hashPassword(password)
	if err != nil {
		return BreakglassCredentials{}, err
	}
	secret := make([]byte, 20)
	_, _ = rand.Read(secret)
	creds := BreakglassCredentials{Email: email, Password: password, ExpiresAt: time.Now().Add(validity).UTC().Truncate(time.Second),
		TOTPURI: totpURI(tenant, email, secret)}
	err = db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
		u, err := q.GetUserByEmail(ctx, email)
		if db.IsNotFound(err) {
			u, err = q.CreateUser(ctx, dbgen.CreateUserParams{Email: email, DisplayName: name})
		}
		if err != nil {
			return err
		}
		if u.Status != "active" {
			return ErrLocked
		}
		for _, r := range roles {
			if err := q.GrantRole(ctx, dbgen.GrantRoleParams{UserID: u.UserID, Role: r}); err != nil {
				return err
			}
		}
		if err := q.UpsertBreakglassCredential(ctx, dbgen.UpsertBreakglassCredentialParams{
			UserID: u.UserID, PasswordHash: hash, TotpSecret: secret, ExpiresAt: creds.ExpiresAt, IssuedBy: operator,
		}); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Event{ActorType: audit.ActorOperator, ActorID: operator, Action: "auth.breakglass_issued",
			TargetType: "user", TargetID: u.UserID, Details: map[string]any{"email": email, "roles": roles, "expires_at": creds.ExpiresAt}})
	})
	return creds, err
}

// RevokeBreakglass deletes the credentials of email and ends the user's sessions.
func RevokeBreakglass(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID, operator, email string) error {
	return db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
		u, err := q.GetUserByEmail(ctx, email)
		if db.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := q.DeleteBreakglassCredential(ctx, u.UserID); err != nil {
			return err
		}
		if _, err := q.RevokeUserSessions(ctx, u.UserID); err != nil {
			return err
		}
		return audit.Record(ctx, q, audit.Event{ActorType: audit.ActorOperator, ActorID: operator, Action: "auth.breakglass_revoked",
			TargetType: "user", TargetID: u.UserID})
	})
}

// BreakglassLogin checks a break-glass sign-in and returns the user ID and the
// session lifetime. The outcome is audited whatever it is.
func (s *Service) BreakglassLogin(ctx context.Context, tenant tenancy.ID, email, password, code, requestID string) (string, time.Duration, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	var (
		userID  string
		maxAge  time.Duration
		outcome = audit.Denied
		reason  string
	)
	now := time.Now()
	err := db.InTenant(ctx, s.Pool, tenant, func(q *dbgen.Queries) error {
		c, err := q.GetBreakglassCredentialForUpdate(ctx, email)
		if db.IsNotFound(err) {
			// Spend the same time as a real check, so timing does not reveal accounts.
			_ = verifyPassword(dummyHash(), password)
			reason = "unknown"
			return ErrBreakglassDenied
		}
		if err != nil {
			return err
		}
		userID = c.UserID
		switch {
		case c.LockedUntil != nil && c.LockedUntil.After(now):
			reason = "locked"
			return ErrBreakglassLocked
		case !c.ExpiresAt.After(now) || c.UserStatus != "active":
			reason = "expired_or_inactive"
			return ErrBreakglassDenied
		}
		step, totpOK := verifyTOTP(c.TotpSecret, code, now, c.LastTotpStep)
		if !verifyPassword(c.PasswordHash, password) || !totpOK {
			reason = "bad_credentials"
			return q.RecordBreakglassFailure(ctx, dbgen.RecordBreakglassFailureParams{
				UserID: c.UserID, MaxFailures: breakglassMaxFailures, LockSeconds: int32(breakglassLock / time.Second),
			})
		}
		if err := q.RecordBreakglassSuccess(ctx, dbgen.RecordBreakglassSuccessParams{UserID: c.UserID, TotpStep: step}); err != nil {
			return err
		}
		outcome, reason = audit.Success, ""
		maxAge = min(BreakglassSessionMaxAge, c.ExpiresAt.Sub(now))
		return q.TouchUserLogin(ctx, dbgen.TouchUserLoginParams{UserID: c.UserID, DisplayName: ""})
	})
	if err != nil && !errors.Is(err, ErrBreakglassDenied) && !errors.Is(err, ErrBreakglassLocked) {
		return "", 0, err
	}
	actor := "breakglass"
	if userID != "" {
		actor = userID
	}
	if aerr := audit.RecordAlone(context.WithoutCancel(ctx), s.Pool, tenant, audit.Event{
		ActorType: audit.ActorUser, ActorID: actor, Action: "auth.breakglass_login", TargetType: "user", TargetID: userID,
		Outcome: outcome, RequestID: requestID, Details: map[string]any{"email": email, "reason": reason},
	}); aerr != nil {
		return "", 0, aerr
	}
	if err != nil {
		return "", 0, err
	}
	if outcome != audit.Success {
		return "", 0, ErrBreakglassDenied
	}
	return userID, maxAge, nil
}

// CreateSessionFor is CreateSession with a shorter absolute lifetime.
func (s *Service) CreateSessionFor(ctx context.Context, tenant tenancy.ID, userID, userAgent string, maxAge time.Duration) (string, time.Time, error) {
	short := *s
	short.MaxAge = min(maxAge, s.maxAge())
	if short.MaxAge <= 0 {
		return "", time.Time{}, ErrBreakglassDenied
	}
	short.IdleTimeout = min(s.idle(), short.MaxAge)
	if short.IdleTimeout < time.Minute {
		short.IdleTimeout = time.Minute
	}
	return short.CreateSession(ctx, tenant, userID, userAgent)
}

func randomString(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemoryKiB, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemoryKiB, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

// dummyHash is verified when no credential exists; built on first use.
var dummyHash = sync.OnceValue(func() string {
	h, _ := hashPassword(randomString(18))
	return h
})

// verifyPassword checks a PHC-formatted Argon2id hash.
func verifyPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil || m > 256*1024 || t > 10 || p == 0 || p > 8 {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) == 0 || len(want) > 64 {
		return false
	}
	verifySlots <- struct{}{}
	defer func() { <-verifySlots }()
	got := argon2.IDKey([]byte(password), salt, t, m, p, uint32(len(want))) //nolint:gosec // len <= 64
	return subtle.ConstantTimeCompare(got, want) == 1
}

func totpURI(tenant tenancy.ID, email string, secret []byte) string {
	label := url.PathEscape("Cost Telemetry (" + tenant.String() + "):" + email)
	v := url.Values{}
	v.Set("secret", base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret))
	v.Set("issuer", "Cost Telemetry")
	v.Set("period", strconv.Itoa(totpPeriod))
	v.Set("digits", "6")
	v.Set("algorithm", "SHA1")
	return "otpauth://totp/" + label + "?" + v.Encode()
}

// totpCode is the RFC 6238 code of a time step.
func totpCode(secret []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step)) //nolint:gosec // time steps are positive
	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1_000_000)
}

// verifyTOTP accepts the code of the current step or one step either side,
// but never a step at or before the last one used (no replay).
func verifyTOTP(secret []byte, code string, now time.Time, lastStep int64) (int64, bool) {
	code = strings.TrimSpace(code)
	if len(code) != 6 {
		return 0, false
	}
	current := now.Unix() / totpPeriod
	for _, step := range []int64{current - 1, current, current + 1} {
		if step <= lastStep {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(totpCode(secret, step)), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

// Cleanup removes expired sessions, login requests and break-glass
// credentials of a tenant and expires stale approval requests. It runs as an
// hourly job.
func Cleanup(ctx context.Context, pool *pgxpool.Pool, tenant tenancy.ID) (int64, error) {
	var total int64
	err := db.InTenant(ctx, pool, tenant, func(q *dbgen.Queries) error {
		for _, f := range []func(context.Context) (int64, error){
			q.DeleteStaleSessions, q.DeleteExpiredLoginRequests, q.ExpireApprovalRequests, q.DeleteExpiredBreakglassCredentials,
		} {
			n, err := f(ctx)
			if err != nil {
				return err
			}
			total += n
		}
		return nil
	})
	return total, err
}
