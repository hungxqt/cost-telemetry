package tenancy

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestParseID(t *testing.T) {
	valid := []string{"a", "acme", "cell-01", "0", strings.Repeat("a", 63)}
	for _, s := range valid {
		if _, err := ParseID(s); err != nil {
			t.Errorf("ParseID(%q) unexpected error: %v", s, err)
		}
	}
	invalid := []string{"", "-acme", "acme-", "Acme", "acme_1", "acme.1", strings.Repeat("a", 64), "a b"}
	for _, s := range invalid {
		if _, err := ParseID(s); err == nil {
			t.Errorf("ParseID(%q) expected error", s)
		}
	}
}

func TestContext(t *testing.T) {
	if _, err := FromContext(context.Background()); !errors.Is(err, ErrNoTenant) {
		t.Fatalf("expected ErrNoTenant, got %v", err)
	}
	ctx := WithID(context.Background(), ID("acme"))
	id, err := FromContext(ctx)
	if err != nil || id != "acme" {
		t.Fatalf("FromContext = %q, %v", id, err)
	}
	if _, err := FromContext(WithID(context.Background(), "")); !errors.Is(err, ErrNoTenant) {
		t.Fatalf("empty tenant must be treated as missing, got %v", err)
	}
}
