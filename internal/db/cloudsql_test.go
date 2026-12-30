package db

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

func testCA(t *testing.T, name string) (*x509.Certificate, *ecdsa.PrivateKey, string) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return cert, key, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// serverCert is issued like a Cloud SQL instance certificate: its name is
// project:instance, not the private IP.
func serverCert(t *testing.T, ca *x509.Certificate, caKey *ecdsa.PrivateKey) []byte {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "contoso-costs:psql-ct-a-prod"},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func peer(t *testing.T, der []byte) tls.ConnectionState {
	t.Helper()
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}
}

func TestVerifyCAChecksTheChainOnly(t *testing.T) {
	ca, caKey, caPEM := testCA(t, "Cloud SQL Server CA")
	other, otherKey, _ := testCA(t, "Another CA")
	tc, err := verifyCA(caPEM)
	if err != nil {
		t.Fatal(err)
	}
	if err := tc.VerifyConnection(peer(t, serverCert(t, ca, caKey))); err != nil {
		t.Errorf("certificate of the instance CA rejected: %v", err)
	}
	if err := tc.VerifyConnection(peer(t, serverCert(t, other, otherKey))); err == nil {
		t.Error("certificate of another CA accepted")
	}
	if err := tc.VerifyConnection(tls.ConnectionState{}); err == nil {
		t.Error("handshake without a certificate accepted")
	}
	if _, err := verifyCA("not pem"); err == nil {
		t.Error("verifyCA accepted a value without a certificate")
	}
}

// During a server CA rotation the bundle holds the current and the upcoming
// CA; a certificate of either is accepted.
func TestVerifyCAAcceptsEveryCAOfTheBundle(t *testing.T) {
	current, currentKey, currentPEM := testCA(t, "Cloud SQL Server CA current")
	upcoming, upcomingKey, upcomingPEM := testCA(t, "Cloud SQL Server CA upcoming")
	tc, err := verifyCA(currentPEM + upcomingPEM)
	if err != nil {
		t.Fatal(err)
	}
	for name, der := range map[string][]byte{"current": serverCert(t, current, currentKey), "upcoming": serverCert(t, upcoming, upcomingKey)} {
		if err := tc.VerifyConnection(peer(t, der)); err != nil {
			t.Errorf("%s CA rejected: %v", name, err)
		}
	}
}
