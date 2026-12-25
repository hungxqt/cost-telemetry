package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"
)

func TestContextAttributesAreAdded(t *testing.T) {
	var buf bytes.Buffer
	logger := New(&buf, Options{Level: slog.LevelInfo, Service: "api", Environment: "local", Version: "dev"})

	ctx := WithAttrs(context.Background(), slog.String("request_id", "r-1"))
	ctx = WithAttrs(ctx, slog.String("tenant_id", "acme"))
	logger.InfoContext(ctx, "hello", slog.Int("n", 1))

	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("log line is not JSON: %v (%s)", err, buf.String())
	}
	for key, want := range map[string]any{
		"msg": "hello", "service": "api", "environment": "local", "version": "dev",
		"request_id": "r-1", "tenant_id": "acme", "n": float64(1),
	} {
		if rec[key] != want {
			t.Errorf("%s = %v, want %v", key, rec[key], want)
		}
	}
}

func TestLevelFilter(t *testing.T) {
	var buf bytes.Buffer
	logger := New(&buf, Options{Level: slog.LevelWarn, Format: "text"})
	logger.Info("dropped")
	if buf.Len() != 0 {
		t.Fatalf("info record should be filtered: %s", buf.String())
	}
}
