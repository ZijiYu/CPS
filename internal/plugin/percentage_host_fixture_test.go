package plugin

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A test-process-only CA lets the unmodified plugin use its fixed Anthropic
// origin through a loopback CONNECT proxy. No custom endpoint or TLS bypass is
// added to production code, and every non-Anthropic CONNECT is rejected.
func newPercentageProxy(t *testing.T, calls *atomic.Int64, root string) (*httptest.Server, string) {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "CPS synthetic upstream"}, DNSNames: []string{"api.anthropic.com"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &private.PublicKey, private)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(private)})
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	certFile := filepath.Join(root, "synthetic-ca.pem")
	if err = os.WriteFile(certFile, certPEM, 0600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	used := map[string]float64{"fixture-a": 20, "fixture-b": 40}
	reset := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("x-api-key")
		if id == "" {
			id = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		}
		mu.Lock()
		defer mu.Unlock()
		value, ok := used[id]
		if !ok {
			http.Error(w, "synthetic credential required", 401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "GET" && r.URL.Path == "/api/oauth/usage" {
			json.NewEncoder(w).Encode(map[string]any{"seven_day": map[string]any{"utilization": value, "resets_at": reset}, "five_hour": map[string]any{"utilization": 0}})
			return
		}
		if r.Method == "POST" && r.URL.Path == "/v1/messages" {
			used[id] += 11
			calls.Add(1)
			io.WriteString(w, `{"id":"synthetic","type":"message","role":"assistant","content":[{"type":"text","text":"fixture"}],"model":"claude-sonnet-4-6","stop_reason":"end_turn","usage":{"input_tokens":1000,"output_tokens":100}}`)
			return
		}
		http.NotFound(w, r)
	})
	upstream := httptest.NewUnstartedServer(handler)
	upstream.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
	upstream.StartTLS()
	t.Cleanup(upstream.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == "/v1/messages" {
			handler.ServeHTTP(w, r)
			return
		}
		if r.Method != "CONNECT" || r.Host != "api.anthropic.com:443" {
			http.Error(w, "external traffic disabled", 502)
			return
		}
		target, err := net.DialTimeout("tcp", upstream.Listener.Addr().String(), time.Second)
		if err != nil {
			http.Error(w, "fixture unavailable", 502)
			return
		}
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			target.Close()
			return
		}
		io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go func() { defer target.Close(); defer client.Close(); io.Copy(target, client) }()
		go func() { defer target.Close(); defer client.Close(); io.Copy(client, target) }()
	}))
	return proxy, certFile
}
