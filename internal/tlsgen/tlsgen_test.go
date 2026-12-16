package tlsgen

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
)

func TestGenerateSelfSignedCertificate(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "certs", "cert.pem")
	keyPath := filepath.Join(dir, "certs", "key.pem")

	if err := GenerateSelfSigned(certPath, keyPath); err != nil {
		t.Fatalf("GenerateSelfSigned: %v", err)
	}

	if _, err := tls.LoadX509KeyPair(certPath, keyPath); err != nil {
		t.Fatalf("LoadX509KeyPair: %v", err)
	}

	raw, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		t.Fatal("failed to decode PEM certificate")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}

	hasLocalhost := false
	for _, dns := range cert.DNSNames {
		if dns == "localhost" {
			hasLocalhost = true
			break
		}
	}
	if !hasLocalhost {
		t.Fatalf("expected localhost SAN in certificate, got %v", cert.DNSNames)
	}
	if len(cert.IPAddresses) == 0 {
		t.Fatal("expected at least one IP SAN (127.0.0.1)")
	}
}

func TestGenerateLocalCAAndSignedServerCert(t *testing.T) {
	dir := t.TempDir()
	caCertPath := filepath.Join(dir, "ca.crt")
	caKeyPath := filepath.Join(dir, "ca-key.pem")
	srvCertPath := filepath.Join(dir, "server.pem")
	srvKeyPath := filepath.Join(dir, "server-key.pem")

	if err := GenerateLocalCAAndServerCert(caCertPath, caKeyPath, srvCertPath, srvKeyPath); err != nil {
		t.Fatalf("GenerateLocalCAAndServerCert: %v", err)
	}

	if _, err := tls.LoadX509KeyPair(srvCertPath, srvKeyPath); err != nil {
		t.Fatalf("LoadX509KeyPair: %v", err)
	}

	caPEM, err := os.ReadFile(caCertPath)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		t.Fatal("failed to add generated CA cert to CertPool")
	}

	srvPEM, err := os.ReadFile(srvCertPath)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(srvPEM)
	if block == nil {
		t.Fatal("failed to decode leaf cert")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := leaf.Verify(x509.VerifyOptions{
		DNSName: "localhost",
		Roots:   roots,
	}); err != nil {
		t.Fatalf("leaf certificate failed verification against generated CA: %v", err)
	}
}
