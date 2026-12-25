//go:build integration

package oidcauth_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/hungxqt/cost-telemetry/internal/db/dbtest"
	"github.com/hungxqt/cost-telemetry/internal/identity"
	"github.com/hungxqt/cost-telemetry/internal/oidcauth"
	"github.com/hungxqt/cost-telemetry/internal/rbac"
	"github.com/hungxqt/cost-telemetry/internal/tenancy"
)

// fakeIdP is a minimal OpenID provider: discovery, JWKS and a token endpoint
// that checks PKCE and issues RS256 ID tokens.
type fakeIdP struct {
	srv    *httptest.Server
	key    *rsa.PrivateKey
	mu     sync.Mutex
	grants map[string]grant
}

type grant struct {
	challenge string
	claims    map[string]any
}

func newIdP(t *testing.T) *fakeIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIdP{key: key, grants: map[string]grant{}}
	mux := http.NewServeMux()
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/authorize", "token_endpoint": f.srv.URL + "/token",
			"jwks_uri": f.srv.URL + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		g, ok := f.grants[r.Form.Get("code")]
		delete(f.grants, r.Form.Get("code"))
		f.mu.Unlock()
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
		raw, err := jwt.Signed(signer).Claims(g.claims).Serialize()
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at", "token_type": "Bearer", "expires_in": 300, "id_token": raw})
	})
	return f
}

// authorize plays the browser and the provider's login page: it reads the
// authorization URL and registers a code for the given claims.
func (f *fakeIdP) authorize(t *testing.T, authURL string, claims map[string]any) (state, code string) {
	t.Helper()
	u, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		t.Fatalf("authorization URL lacks PKCE: %s", authURL)
	}
	full := map[string]any{"iss": f.srv.URL, "aud": "ct-client", "exp": time.Now().Add(5 * time.Minute).Unix(),
		"iat": time.Now().Unix(), "nonce": q.Get("nonce")}
	for k, v := range claims {
		full[k] = v
	}
	code = rand.Text()
	f.mu.Lock()
	f.grants[code] = grant{challenge: q.Get("code_challenge"), claims: full}
	f.mu.Unlock()
	return q.Get("state"), code
}

func TestOIDCLoginSessionsAndMakerChecker(t *testing.T) {
	ctx := context.Background()
	e := dbtest.New(t)
	tenant := e.Tenant(t, "tenant-a")
	idp := newIdP(t)
	ids := &identity.Service{Pool: e.App}
	flow := &oidcauth.Flow{Identity: ids, RedirectURL: "http://localhost/api/v1/auth/callback"}

	if _, err := flow.Start(ctx, tenant, "/"); !errors.Is(err, oidcauth.ErrNoSSO) {
		t.Fatalf("login without SSO: %v", err)
	}
	if _, err := identity.ConfigureSSO(ctx, e.Owner, tenant, "operator:test", identity.SSO{
		Issuer: idp.srv.URL, ClientID: "ct-client", AllowedEmailDomains: []string{"example.com"},
	}); err != nil {
		t.Fatal(err)
	}
	adminA, err := identity.BootstrapAdmin(ctx, e.Owner, tenant, "operator:test", "Alice@Example.com", "Alice")
	if err != nil {
		t.Fatal(err)
	}

	login := func(claims map[string]any) (oidcauth.Result, error) {
		authURL, err := flow.Start(ctx, tenant, "/#/explorer")
		if err != nil {
			t.Fatal(err)
		}
		state, code := idp.authorize(t, authURL, claims)
		return flow.Callback(ctx, state, code, "req-1")
	}

	// A pre-provisioned user signs in and is linked to the provider's subject.
	res, err := login(map[string]any{"sub": "alice-sub", "email": "alice@example.com", "email_verified": true, "name": "Alice A."})
	if err != nil {
		t.Fatalf("first login: %v", err)
	}
	if res.UserID != adminA || res.ReturnTo != "/#/explorer" || res.Tenant != tenant {
		t.Fatalf("login result = %+v", res)
	}
	cookie, _, err := ids.CreateSession(ctx, tenant, res.UserID, "test")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := ids.Lookup(ctx, cookie)
	if err != nil || sess.UserID != adminA || len(sess.Roles) != 1 || sess.Roles[0] != rbac.TenantAdmin {
		t.Fatalf("session = %+v, %v", sess, err)
	}
	if _, err := ids.Lookup(ctx, "tenant-b"+cookie[len("tenant-a"):]); !errors.Is(err, identity.ErrNoSession) {
		t.Error("a session must not resolve in another tenant")
	}

	// A replayed state, a wrong nonce and unknown users are refused.
	authURL, _ := flow.Start(ctx, tenant, "/")
	state, code := idp.authorize(t, authURL, map[string]any{"sub": "alice-sub", "email": "alice@example.com"})
	if _, err := flow.Callback(ctx, state, code, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := flow.Callback(ctx, state, code, ""); !errors.Is(err, oidcauth.ErrInvalidState) {
		t.Errorf("state reuse: %v", err)
	}
	authURL, _ = flow.Start(ctx, tenant, "/")
	state, code = idp.authorize(t, authURL, map[string]any{"sub": "alice-sub", "nonce": "forged"})
	if _, err := flow.Callback(ctx, state, code, ""); !errors.Is(err, oidcauth.ErrToken) {
		t.Errorf("forged nonce: %v", err)
	}
	if _, err := login(map[string]any{"sub": "mallory", "email": "mallory@example.com", "email_verified": true}); !errors.Is(err, identity.ErrNotProvisioned) {
		t.Errorf("unknown user: %v", err)
	}
	if _, err := login(map[string]any{"sub": "eve", "email": "eve@evil.test", "email_verified": true}); !errors.Is(err, identity.ErrDomainForbidden) {
		t.Errorf("foreign domain: %v", err)
	}

	// Maker-checker: Alice asks to make Bob an admin; she cannot approve it.
	actorA := identity.Actor{UserID: adminA, RequestID: "req-2"}
	bob, change, err := ids.CreateUser(ctx, tenant, actorA, "bob@example.com", "Bob", []string{"viewer", "tenant_admin"})
	if err != nil {
		t.Fatal(err)
	}
	if len(change.Applied.Grant) != 1 || change.Approval == nil {
		t.Fatalf("viewer applies at once, tenant_admin needs approval: %+v", change)
	}
	adminPerms := rbac.PermissionsOf([]rbac.Role{rbac.TenantAdmin})
	if _, err := ids.Decide(ctx, tenant, actorA, adminPerms, change.Approval.ID, true, ""); !errors.Is(err, identity.ErrSelfApproval) {
		t.Fatalf("self approval: %v", err)
	}
	adminC, err := identity.BootstrapAdmin(ctx, e.Owner, tenant, "operator:test", "carol@example.com", "Carol")
	if err != nil {
		t.Fatal(err)
	}
	viewerPerms := rbac.PermissionsOf([]rbac.Role{rbac.Approver})
	if _, err := ids.Decide(ctx, tenant, identity.Actor{UserID: adminC}, viewerPerms, change.Approval.ID, true, ""); !errors.Is(err, identity.ErrForbidden) {
		t.Errorf("an approver without users:manage decided a role change: %v", err)
	}
	if _, err := ids.Decide(ctx, tenant, identity.Actor{UserID: adminC}, adminPerms, change.Approval.ID, true, "ok"); err != nil {
		t.Fatal(err)
	}
	users, _ := ids.ListUsers(ctx, tenant)
	for _, u := range users {
		if u.ID == bob.ID && len(u.Roles) != 2 {
			t.Errorf("Bob's roles after approval: %v", u.Roles)
		}
	}
	if _, err := ids.Decide(ctx, tenant, identity.Actor{UserID: adminC}, adminPerms, change.Approval.ID, true, ""); !errors.Is(err, identity.ErrNotPending) {
		t.Errorf("deciding twice: %v", err)
	}

	// Locking a user ends their sessions; nobody can lock themselves.
	if err := ids.SetLocked(ctx, tenant, actorA, adminA, true); !errors.Is(err, identity.ErrSelf) {
		t.Errorf("self lock: %v", err)
	}
	if err := ids.SetLocked(ctx, tenant, identity.Actor{UserID: adminC}, adminA, true); err != nil {
		t.Fatal(err)
	}
	if _, err := ids.Lookup(ctx, cookie); !errors.Is(err, identity.ErrNoSession) {
		t.Error("a locked user's session must stop working")
	}
	if _, err := login(map[string]any{"sub": "alice-sub", "email": "alice@example.com"}); !errors.Is(err, identity.ErrLocked) {
		t.Errorf("locked user login: %v", err)
	}
}

func TestRolesFromClaimCreateUsers(t *testing.T) {
	ctx := context.Background()
	e := dbtest.New(t)
	tenant := tenancy.ID("tenant-a")
	e.Tenant(t, tenant.String())
	idp := newIdP(t)
	ids := &identity.Service{Pool: e.App}
	flow := &oidcauth.Flow{Identity: ids, RedirectURL: "http://localhost/api/v1/auth/callback"}
	if _, err := identity.ConfigureSSO(ctx, e.Owner, tenant, "operator:test", identity.SSO{
		Issuer: idp.srv.URL, ClientID: "ct-client", RolesClaim: "groups",
		RoleMapping: map[string]string{"cost-analysts": "finops_analyst", "cost-viewers": "viewer"},
	}); err != nil {
		t.Fatal(err)
	}
	authURL, _ := flow.Start(ctx, tenant, "/")
	state, code := idp.authorize(t, authURL, map[string]any{"sub": "dan", "email": "dan@corp.test", "email_verified": true,
		"groups": []string{"cost-analysts", "unrelated"}})
	res, err := flow.Callback(ctx, state, code, "")
	if err != nil {
		t.Fatal(err)
	}
	cookie, _, _ := ids.CreateSession(ctx, tenant, res.UserID, "")
	sess, err := ids.Lookup(ctx, cookie)
	if err != nil || len(sess.Roles) != 1 || sess.Roles[0] != rbac.FinOpsAnalyst {
		t.Fatalf("roles from claim: %+v, %v", sess, err)
	}
	// Group changes at the provider replace the roles at the next login.
	authURL, _ = flow.Start(ctx, tenant, "/")
	state, code = idp.authorize(t, authURL, map[string]any{"sub": "dan", "email": "dan@corp.test", "groups": "cost-viewers"})
	if _, err := flow.Callback(ctx, state, code, ""); err != nil {
		t.Fatal(err)
	}
	sess, _ = ids.Lookup(ctx, cookie)
	if len(sess.Roles) != 1 || sess.Roles[0] != rbac.Viewer {
		t.Errorf("roles after the group change: %v", sess.Roles)
	}
}
