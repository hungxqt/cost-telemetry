package azureid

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

const clientID = "11111111-2222-3333-4444-555555555555"

func env(endpoint, header string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		switch k {
		case "IDENTITY_ENDPOINT":
			return endpoint, endpoint != ""
		case "IDENTITY_HEADER":
			return header, header != ""
		}
		return "", false
	}
}

func TestTokenRequestAndCache(t *testing.T) {
	var calls atomic.Int32
	now := time.Unix(1_800_000_000, 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("X-IDENTITY-HEADER") != "hdr" {
			t.Errorf("identity header = %q", r.Header.Get("X-IDENTITY-HEADER"))
		}
		q := r.URL.Query()
		if q.Get("resource") != ResourceStorage || q.Get("api-version") != apiVersion || q.Get("client_id") != clientID {
			t.Errorf("query = %v", q)
		}
		_, _ = fmt.Fprintf(w, `{"access_token":"tok-%d","expires_on":"%d","token_type":"Bearer"}`, calls.Load(), now.Add(time.Hour).Unix())
	}))
	defer srv.Close()
	s := &Source{ClientID: clientID, Lookup: env(srv.URL+"/msi/token", "hdr"), HTTP: srv.Client(), Now: func() time.Time { return now }}
	for i := 0; i < 2; i++ {
		tok, err := s.Token(context.Background(), ResourceStorage)
		if err != nil {
			t.Fatal(err)
		}
		if tok.Value() != "tok-1" {
			t.Fatalf("token = %q, want the cached tok-1", tok.Value())
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
	now = now.Add(56 * time.Minute) // within the 5-minute skew: renew
	tok, err := s.Token(context.Background(), ResourceStorage)
	if err != nil || tok.Value() != "tok-2" {
		t.Fatalf("renewed token = %q, %v", tok.Value(), err)
	}
	if got := fmt.Sprint(tok); strings.Contains(got, "tok-") {
		t.Fatalf("token printed its value: %s", got)
	}
}

func TestExpiresInAndNumericExpiresOn(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	for _, body := range []string{
		`{"access_token":"a","expires_in":"3600"}`,
		fmt.Sprintf(`{"access_token":"a","expires_on":%d}`, now.Add(time.Hour).Unix()),
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		s := &Source{ClientID: clientID, Lookup: env(srv.URL, "h"), HTTP: srv.Client(), Now: func() time.Time { return now }}
		tok, err := s.Token(context.Background(), ResourceKeyVault)
		srv.Close()
		if err != nil || !tok.Expiry.Equal(now.Add(time.Hour)) {
			t.Fatalf("%s: expiry %v, %v", body, tok.Expiry, err)
		}
	}
}

func TestErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_request","access_token":"leak"}`))
	}))
	defer srv.Close()
	cases := []struct {
		name string
		s    *Source
		want string
	}{
		{"bad client id", &Source{ClientID: "x", Lookup: env(srv.URL, "h")}, "not a GUID"},
		{"no identity", &Source{ClientID: clientID, Lookup: env("", "")}, "IDENTITY_ENDPOINT"},
		{"remote endpoint", &Source{ClientID: clientID, Lookup: env("http://203.0.113.7/msi/token", "h")}, "not a local address"},
		{"bad scheme", &Source{ClientID: clientID, Lookup: env("file:///tmp/x", "h")}, "not an http URL"},
		{"endpoint error", &Source{ClientID: clientID, Lookup: env(srv.URL, "h"), HTTP: srv.Client()}, "returned 400"},
	}
	for _, c := range cases {
		_, err := c.s.Token(context.Background(), ResourceStorage)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), "leak") {
			t.Errorf("%s: error leaks the token: %v", c.name, err)
		}
	}
}

func TestBearer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"abc","expires_in":3600}`))
	}))
	defer srv.Close()
	s := &Source{ClientID: clientID, Lookup: env(srv.URL, "h"), HTTP: srv.Client()}
	v, err := s.Bearer(ResourcePostgres)(context.Background())
	if err != nil || v != "abc" {
		t.Fatalf("bearer = %q, %v", v, err)
	}
}
