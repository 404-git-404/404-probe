package panelproto

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestEdgeAddress(t *testing.T) {
	names := []string{"panel.example.com", "panel-b.example.com"}
	for address, want := range map[string]string{
		"panel.example.com:443":   "agent.example.com:443",
		"PANEL-B.example.com:443": "agent.example.com:443",
		"api.cloudflare.com:443":  "api.cloudflare.com:443",
		"127.0.0.1:18974":         "127.0.0.1:18974",
		"no-port":                 "no-port",
	} {
		if got := edgeAddress(address, "https://agent.example.com", names); got != want {
			t.Errorf("%s: %s, want %s", address, got, want)
		}
	}
	if got := edgeAddress("panel.example.com:443", "https://[::1]:8443", names); got != "[::1]:443" {
		t.Errorf("IPv6 agent origin: %s, want [::1]:443", got)
	}
}

// A name under .invalid never resolves, so this answers only if it is not looked up.
func TestEdgeTransportNeverLooksTheNameUp(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.Host) }))
	defer server.Close()
	address, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: EdgeTransport(func() (string, []string) { return server.URL, []string{"panel.invalid"} })}
	response, err := client.Get("http://panel.invalid:" + address.Port() + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	if string(body) != "panel.invalid:"+address.Port() {
		t.Fatalf("asked for %q", body)
	}
}

func selfSignedTLSServer(t *testing.T, dnsName string) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: dnsName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{dnsName},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.TLS.ServerName+"|"+r.Host)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, pool
}

// TLS still verifies the certificate and sends SNI for the requested new host,
// not the Agent host whose address is dialed.
func TestEdgeTransportVerifiesNewHostnameTLS(t *testing.T) {
	goodServer, goodPool := selfSignedTLSServer(t, "panel.invalid")
	goodAddr, err := url.Parse(goodServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	goodTransport := EdgeTransport(func() (string, []string) { return goodServer.URL, []string{"panel.invalid"} })
	goodTransport.TLSClientConfig = &tls.Config{RootCAs: goodPool}
	resp, err := (&http.Client{Transport: goodTransport}).Get("https://panel.invalid:" + goodAddr.Port() + "/")
	if err != nil {
		t.Fatalf("cert for panel.invalid should pass: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "panel.invalid|panel.invalid:"+goodAddr.Port() {
		t.Fatalf("SNI/Host = %q", body)
	}

	wrongServer, wrongPool := selfSignedTLSServer(t, "agent.example.com")
	wrongAddr, err := url.Parse(wrongServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	wrongTransport := EdgeTransport(func() (string, []string) { return wrongServer.URL, []string{"panel.invalid"} })
	wrongTransport.TLSClientConfig = &tls.Config{RootCAs: wrongPool}
	if resp, err := (&http.Client{Transport: wrongTransport}).Get("https://panel.invalid:" + wrongAddr.Port() + "/"); err == nil {
		resp.Body.Close()
		t.Fatal("cert valid only for agent.example.com was accepted for panel.invalid")
	}
}
