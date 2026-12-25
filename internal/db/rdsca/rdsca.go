// Package rdsca embeds the Amazon RDS certificate bundle, so that database
// connections verify the server certificate (sslmode verify-full) without a
// file in the image. Source: https://truststore.pki.rds.amazonaws.com/global/global-bundle.pem
// (SHA-256 90a6f1a7978a1b1b096dca6c57511ca48d3b8cf052f8e704baf358f34ea2f21b,
// fetched 2026-12-25). Dependabot does not track it: refresh it when AWS
// announces a new certificate authority.
package rdsca

import (
	"crypto/x509"
	_ "embed"
	"errors"
)

//go:embed global-bundle.pem
var bundle []byte

// Pool returns the RDS certificate authorities.
func Pool() (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(bundle) {
		return nil, errors.New("rdsca: the embedded bundle has no certificates")
	}
	return pool, nil
}
