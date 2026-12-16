package tlsgen

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"

	"easydav/internal/netinfo"
)

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	return rand.Int(rand.Reader, limit)
}

func collectLocalSANs() ([]string, []net.IP) {
	hostname, _ := os.Hostname()
	dnsNames := []string{"localhost"}
	if hostname != "" && hostname != "localhost" {
		dnsNames = append(dnsNames, hostname, hostname+".local")
	}

	ipSet := map[string]struct{}{
		"127.0.0.1": {},
		"::1":       {},
	}
	for _, info := range netinfo.ListLocalIPs() {
		ipSet[info.IP] = struct{}{}
	}
	var ips []net.IP
	for s := range ipSet {
		if ip := net.ParseIP(s); ip != nil {
			ips = append(ips, ip)
		}
	}
	return dnsNames, ips
}

func writePEMFile(filePath, pemType string, der []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(filePath), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filePath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	defer f.Close()
	return pem.Encode(f, &pem.Block{Type: pemType, Bytes: der})
}

// GenerateSelfSigned creates a self-signed ECDSA P-256 TLS certificate and private key
// including localhost, 127.0.0.1, ::1, and all detected local LAN IPv4 addresses.
func GenerateSelfSigned(certPath, keyPath string) error {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return fmt.Errorf("generate serial: %w", err)
	}

	dnsNames, ips := collectLocalSANs()
	now := time.Now()
	tmpl := x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization: []string{"EasyDAV Local Server"},
			CommonName:   "EasyDAV Self-Signed",
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		return fmt.Errorf("create certificate: %w", err)
	}
	if err := writePEMFile(certPath, "CERTIFICATE", derBytes, 0o644); err != nil {
		return fmt.Errorf("write cert: %w", err)
	}
	keyBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return fmt.Errorf("marshal key: %w", err)
	}
	if err := writePEMFile(keyPath, "EC PRIVATE KEY", keyBytes, 0o600); err != nil {
		return fmt.Errorf("write key: %w", err)
	}
	return nil
}

// GenerateLocalCAAndServerCert creates a reusable local EasyDAV Root CA (or loads an existing one)
// and issues a server leaf certificate signed by that CA for localhost and all detected LAN IPs.
// Installing caCertPath once on client devices eliminates HTTPS browser and Windows Explorer warnings.
func GenerateLocalCAAndServerCert(caCertPath, caKeyPath, serverCertPath, serverKeyPath string) error {
	caCert, caKey, err := loadOrCreateCA(caCertPath, caKeyPath)
	if err != nil {
		return err
	}

	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("generate server key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return fmt.Errorf("generate server serial: %w", err)
	}

	dnsNames, ips := collectLocalSANs()
	now := time.Now()
	srvTmpl := x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization: []string{"EasyDAV"},
			CommonName:   "EasyDAV Local Server",
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(825 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
	}

	leafDER, err := x509.CreateCertificate(rand.Reader, &srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		return fmt.Errorf("sign server cert: %w", err)
	}

	// Write full chain (leaf + CA) so clients validate seamlessly.
	if err := os.MkdirAll(filepath.Dir(serverCertPath), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(serverCertPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("open server cert: %w", err)
	}
	if err := pem.Encode(f, &pem.Block{Type: "CERTIFICATE", Bytes: leafDER}); err != nil {
		_ = f.Close()
		return err
	}
	if err := pem.Encode(f, &pem.Block{Type: "CERTIFICATE", Bytes: caCert.Raw}); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}

	keyBytes, err := x509.MarshalECPrivateKey(srvKey)
	if err != nil {
		return fmt.Errorf("marshal server key: %w", err)
	}
	if err := writePEMFile(serverKeyPath, "EC PRIVATE KEY", keyBytes, 0o600); err != nil {
		return fmt.Errorf("write server key: %w", err)
	}
	return nil
}

func loadOrCreateCA(caCertPath, caKeyPath string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	if certPEM, err := os.ReadFile(caCertPath); err == nil {
		if keyPEM, err2 := os.ReadFile(caKeyPath); err2 == nil {
			cb, _ := pem.Decode(certPEM)
			kb, _ := pem.Decode(keyPEM)
			if cb != nil && kb != nil {
				if c, err3 := x509.ParseCertificate(cb.Bytes); err3 == nil && c.IsCA && time.Now().Before(c.NotAfter.Add(-30*24*time.Hour)) {
					if k, err4 := x509.ParseECPrivateKey(kb.Bytes); err4 == nil {
						return c, k, nil
					}
				}
			}
		}
	}

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("generate CA key: %w", err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, nil, fmt.Errorf("generate CA serial: %w", err)
	}
	now := time.Now()
	caTmpl := x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization: []string{"EasyDAV"},
			CommonName:   "EasyDAV Local Root CA",
		},
		NotBefore:             now.Add(-5 * time.Minute),
		NotAfter:              now.Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, &caTmpl, &caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, nil, fmt.Errorf("create CA cert: %w", err)
	}
	if err := writePEMFile(caCertPath, "CERTIFICATE", caDER, 0o644); err != nil {
		return nil, nil, fmt.Errorf("write CA cert: %w", err)
	}
	caKeyBytes, err := x509.MarshalECPrivateKey(caKey)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal CA key: %w", err)
	}
	if err := writePEMFile(caKeyPath, "EC PRIVATE KEY", caKeyBytes, 0o600); err != nil {
		return nil, nil, fmt.Errorf("write CA key: %w", err)
	}
	parsed, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, nil, err
	}
	return parsed, caKey, nil
}
