package rdsca

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestBundle(t *testing.T) {
	sum := sha256.Sum256(bundle)
	if got := hex.EncodeToString(sum[:]); got != "90a6f1a7978a1b1b096dca6c57511ca48d3b8cf052f8e704baf358f34ea2f21b" {
		t.Errorf("bundle changed (sha256 %s); update the comment in rdsca.go with its source and date", got)
	}
	if _, err := Pool(); err != nil {
		t.Fatal(err)
	}
}
