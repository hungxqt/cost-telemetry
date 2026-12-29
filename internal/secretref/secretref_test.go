package secretref

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

const kvRef = "azure-kv:https://ct-dev-kv.vault.azure.net/secrets/smtp-password"

// toServer sends every request to srv, keeping the path and query, so that
// references keep their real vault host.
type toServer struct{ srv *httptest.Server }

func (t toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	u, _ := url.Parse(t.srv.URL)
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = u.Scheme, u.Host
	return t.srv.Client().Transport.RoundTrip(r)
}

func TestValid(t *testing.T) {
	for ref, want := range map[string]bool{
		"env:CT_SMTP_PASSWORD": true,
		"aws-sm:arn:aws:secretsmanager:ap-southeast-1:111122223333:secret:ct/smtp-AbCd": true,
		kvRef: true,
		"azure-kv:https://ct-dev-kv.vault.azure.net/secrets/smtp-password/0123456789abcdef0123456789abcdef": true,
		"azure-kv:https://evil.example.com/secrets/x":                                                       false,
		"azure-kv:http://ct-dev-kv.vault.azure.net/secrets/x":                                               false,
		"azure-kv:https://ct-dev-kv.vault.azure.net/keys/x":                                                 false,
		"azure-kv:https://ct-dev-kv.vault.azure.net/secrets/a/b":                                            false,
		"azure-kv:https://ct-dev-kv.vault.azure.net.evil.com/secrets/x":                                     false,
		"env:lower": false,
	} {
		if got := Valid(ref); got != want {
			t.Errorf("Valid(%q) = %v, want %v", ref, got, want)
		}
	}
}

type fakeSM struct{ calls int }

func (f *fakeSM) GetSecretValue(context.Context, *secretsmanager.GetSecretValueInput, ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	f.calls++
	return &secretsmanager.GetSecretValueOutput{SecretString: aws.String("from-sm")}, nil
}

func TestResolveEnvAndSecretsManager(t *testing.T) {
	sm := &fakeSM{}
	r := &Resolver{Lookup: func(k string) (string, bool) { return "v-" + k, k == "CT_X" }, Secrets: sm}
	if v, err := r.Resolve(context.Background(), "env:CT_X"); err != nil || v != "v-CT_X" {
		t.Fatalf("env = %q, %v", v, err)
	}
	if _, err := r.Resolve(context.Background(), "env:CT_MISSING"); err == nil {
		t.Fatal("a missing variable resolved")
	}
	ref := "aws-sm:arn:aws:secretsmanager:ap-southeast-1:111122223333:secret:ct/x-AbCd"
	for i := 0; i < 2; i++ {
		if v, err := r.Resolve(context.Background(), ref); err != nil || v != "from-sm" {
			t.Fatalf("aws-sm = %q, %v", v, err)
		}
	}
	if sm.calls != 1 {
		t.Fatalf("Secrets Manager calls = %d, want 1 (cached)", sm.calls)
	}
	if _, err := r.Resolve(context.Background(), kvRef); err == nil || !strings.Contains(err.Error(), "Key Vault is not configured") {
		t.Fatalf("azure-kv without Key Vault: %v", err)
	}
}

func TestKeyVaultGetAndPut(t *testing.T) {
	var gets atomic.Int32
	var stored string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer kv-token" || r.URL.Query().Get("api-version") != KeyVaultAPIVersion {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/secrets/smtp-password":
			gets.Add(1)
			_, _ = io.WriteString(w, `{"value":"s3cret","id":"x"}`)
		case r.Method == http.MethodPut && r.URL.Path == "/secrets/breakglass":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			stored = body["value"]
			_ = json.NewEncoder(w).Encode(map[string]string{"value": stored})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":{"code":"SecretNotFound","message":"no"}}`)
		}
	}))
	defer srv.Close()
	r := &Resolver{KeyVault: func(context.Context) (string, error) { return "kv-token", nil }, HTTP: &http.Client{Transport: toServer{srv}}}
	for i := 0; i < 2; i++ {
		v, err := r.Resolve(context.Background(), kvRef)
		if err != nil || v != "s3cret" {
			t.Fatalf("resolve = %q, %v", v, err)
		}
	}
	if gets.Load() != 1 {
		t.Fatalf("Key Vault reads = %d, want 1 (cached)", gets.Load())
	}
	_, err := r.Resolve(context.Background(), "azure-kv:https://ct-dev-kv.vault.azure.net/secrets/other")
	if err == nil || !strings.Contains(err.Error(), "404 SecretNotFound") {
		t.Fatalf("missing secret: %v", err)
	}
	if err := r.Put(context.Background(), "azure-kv:https://ct-dev-kv.vault.azure.net/secrets/breakglass", `{"a":1}`); err != nil {
		t.Fatal(err)
	}
	if stored != `{"a":1}` {
		t.Fatalf("stored = %q", stored)
	}
	if err := r.Put(context.Background(), "azure-kv:https://ct-dev-kv.vault.azure.net/secrets/breakglass/0123456789abcdef0123456789abcdef", "x"); err == nil {
		t.Fatal("a versioned URL was written")
	}
	if err := r.Put(context.Background(), "env:CT_X", "x"); err == nil {
		t.Fatal("an env reference was written")
	}
}
