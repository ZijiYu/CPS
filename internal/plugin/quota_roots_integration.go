//go:build cpsintegration

package plugin

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"os"
)

// This hook is excluded from every normal build/release. macOS ignores
// SSL_CERT_FILE; the test-only library therefore needs its own synthetic CA.
func configureQuotaTrust(t *http.Transport) error {
	path := os.Getenv("CPS_TEST_CA_FILE")
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(raw) {
		return errors.New("invalid synthetic CA")
	}
	t.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return nil
}
