package provider

import (
	"errors"
	"fmt"
	"testing"
)

func TestEveryProviderDescribesEveryCapability(t *testing.T) {
	for _, d := range All() {
		if len(d.Kinds) == 0 || len(d.Schemas) == 0 {
			t.Errorf("%s has no kinds or schemas", d.Name)
		}
		for _, c := range AllCapabilities {
			s, ok := d.Capabilities[c]
			if !ok {
				t.Errorf("%s does not say whether it supports %s", d.Name, c)
			}
			if s.Detail == "" {
				t.Errorf("%s %s has no detail: say what is used or why it is unsupported", d.Name, c)
			}
		}
		if rec := d.Capabilities[CapReconciliation]; rec.Supported && rec.Assurance == "" {
			t.Errorf("%s reconciliation has no assurance", d.Name)
		}
		for _, k := range d.Kinds {
			if p, err := ProviderOf(k); err != nil || p != d.Name {
				t.Errorf("kind %s maps to %s, %v", k, p, err)
			}
		}
	}
	if gcp, _ := Describe(GCP); gcp.Capabilities[CapReconciliation].Assurance != AssuranceSameOrigin {
		t.Error("the GCP cross-check must not be described as independent")
	}
}

func TestStatusOf(t *testing.T) {
	err := fmt.Errorf("collect: %w", Errorf(StatusPermissionDenied, "blob_forbidden", "denied"))
	if s, code := StatusOf(err); s != StatusPermissionDenied || code != "blob_forbidden" {
		t.Errorf("StatusOf = %s %s", s, code)
	}
	if s, _ := StatusOf(errors.New("boom")); s != StatusFailed {
		t.Errorf("plain error = %s", s)
	}
	if Retryable(Errorf(StatusPermissionDenied, "x", "y")) || !Retryable(Errorf(StatusUnavailable, "x", "y")) {
		t.Error("Retryable is wrong")
	}
	if _, err := ParseName("oracle"); err == nil {
		t.Error("unknown provider accepted")
	}
}
