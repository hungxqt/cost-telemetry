package gcpid

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTokenScopesAndCache(t *testing.T) {
	var calls atomic.Int32
	now := time.Unix(1_800_000_000, 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Metadata-Flavor") != "Google" || r.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		n := calls.Add(1)
		_, _ = fmt.Fprintf(w, `{"access_token":"tok-%d-%s","expires_in":3599,"token_type":"Bearer"}`, n, r.URL.Query().Get("scopes"))
	}))
	defer srv.Close()
	s := &Source{Endpoint: srv.URL, HTTP: srv.Client(), Now: func() time.Time { return now }}
	a, err := s.Token(context.Background(), ScopeSQLLogin)
	if err != nil || a.Value() != "tok-1-"+ScopeSQLLogin {
		t.Fatalf("sql token = %q, %v", a.Value(), err)
	}
	b, _ := s.Token(context.Background(), ScopeSQLLogin)
	if b.Value() != a.Value() || calls.Load() != 1 {
		t.Fatalf("not cached: %q after %d calls", b.Value(), calls.Load())
	}
	c, _ := s.Token(context.Background())
	if c.Value() != "tok-2-" {
		t.Fatalf("default scopes token = %q", c.Value())
	}
	now = now.Add(56 * time.Minute)
	d, _ := s.Token(context.Background(), ScopeSQLLogin)
	if d.Value() != "tok-3-"+ScopeSQLLogin {
		t.Fatalf("renewed token = %q", d.Value())
	}
	if strings.Contains(fmt.Sprint(d), "tok-") {
		t.Fatal("token printed its value")
	}
}

func TestEmailAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/computeMetadata/v1/instance/service-accounts/default/email":
			_, _ = w.Write([]byte("ct-a-prod-ingest@contoso-costs.iam.gserviceaccount.com\n"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	s := &Source{Endpoint: srv.URL, HTTP: srv.Client()}
	if e, err := s.Email(context.Background()); err != nil || e != "ct-a-prod-ingest@contoso-costs.iam.gserviceaccount.com" {
		t.Fatalf("email = %q, %v", e, err)
	}
	if _, err := s.Token(context.Background()); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("missing token endpoint: %v", err)
	}
	for _, bad := range []string{"https://metadata.google.internal", "http://203.0.113.9", "file:///x"} {
		if _, err := (&Source{Endpoint: bad}).Token(context.Background()); err == nil {
			t.Errorf("endpoint %q accepted", bad)
		}
	}
	if _, err := (&Source{}).base(); err != nil {
		t.Errorf("default endpoint: %v", err)
	}
}
