package tlscert

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// leafOf returns the parsed current leaf, failing if there is none.
func leafOf(t *testing.T, m *Manager) *x509.Certificate {
	t.Helper()
	cert := m.current.Load()
	if cert == nil || cert.Leaf == nil {
		t.Fatal("no current leaf")
	}
	return cert.Leaf
}

// verifyChain checks the leaf is signed by the manager's CA.
func verifyChain(t *testing.T, m *Manager, leaf *x509.Certificate) {
	t.Helper()
	roots := x509.NewCertPool()
	roots.AddCert(m.caCert)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		t.Fatalf("leaf does not verify against the CA: %v", err)
	}
}

func TestGeneratesAndCoversLoopback(t *testing.T) {
	dir := t.TempDir()
	m, err := New(Options{Data: dir})
	if err != nil {
		t.Fatal(err)
	}
	leaf := leafOf(t, m)
	verifyChain(t, m, leaf)

	if err := leaf.VerifyHostname("localhost"); err != nil {
		t.Errorf("leaf does not cover localhost: %v", err)
	}
	hasIP := func(want net.IP) bool {
		for _, ip := range leaf.IPAddresses {
			if ip.Equal(want) {
				return true
			}
		}
		return false
	}
	if !hasIP(net.IPv4(127, 0, 0, 1)) {
		t.Error("leaf does not cover 127.0.0.1")
	}

	// the CA and leaf are persisted
	for _, name := range []string{"ca.crt", "ca.key", "leaf.crt", "leaf.key"} {
		if _, err := os.Stat(filepath.Join(dir, ".threecchi", "tls", name)); err != nil {
			t.Errorf("missing %s: %v", name, err)
		}
	}
}

func TestHostnameSANs(t *testing.T) {
	dir := t.TempDir()
	host := "s3.example.test"
	m, err := New(Options{Data: dir, Hostname: func() string { return host }})
	if err != nil {
		t.Fatal(err)
	}
	leaf := leafOf(t, m)
	if err := leaf.VerifyHostname(host); err != nil {
		t.Errorf("leaf does not cover %s: %v", host, err)
	}
	if err := leaf.VerifyHostname("bucket." + host); err != nil {
		t.Errorf("leaf does not cover the *.%s wildcard: %v", host, err)
	}
}

func TestReusesCAAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	m1, err := New(Options{Data: dir})
	if err != nil {
		t.Fatal(err)
	}
	serial1 := m1.caCert.SerialNumber.String()

	m2, err := New(Options{Data: dir})
	if err != nil {
		t.Fatal(err)
	}
	if got := m2.caCert.SerialNumber.String(); got != serial1 {
		t.Errorf("CA regenerated across restart: %s != %s", got, serial1)
	}
}

func TestRegeneratesOnSANDrift(t *testing.T) {
	dir := t.TempDir()
	host := ""
	m, err := New(Options{Data: dir, Hostname: func() string { return host }})
	if err != nil {
		t.Fatal(err)
	}
	before := leafOf(t, m).SerialNumber.String()

	// the configured hostname changes: the SAN set drifts and the leaf
	// must be replaced even though it has not expired
	host = "new.example.test"
	if err := m.ensureLeaf(); err != nil {
		t.Fatal(err)
	}
	leaf := leafOf(t, m)
	if leaf.SerialNumber.String() == before {
		t.Error("leaf not regenerated after SAN drift")
	}
	if err := leaf.VerifyHostname(host); err != nil {
		t.Errorf("regenerated leaf does not cover %s: %v", host, err)
	}
}

func TestExpiringSoon(t *testing.T) {
	m := &Manager{validity: time.Hour} // renews within the last 20 minutes
	now := time.Now()
	if m.expiringSoon(&x509.Certificate{NotAfter: now.Add(50 * time.Minute)}) {
		t.Error("a leaf with 50m left should not be expiring soon")
	}
	if !m.expiringSoon(&x509.Certificate{NotAfter: now.Add(10 * time.Minute)}) {
		t.Error("a leaf with 10m left should be expiring soon")
	}
	if !m.expiringSoon(&x509.Certificate{NotAfter: now.Add(-time.Minute)}) {
		t.Error("an already-expired leaf should be expiring soon")
	}
}

func TestEnsureLeafRenewsNearExpiry(t *testing.T) {
	dir := t.TempDir()
	m, err := New(Options{Data: dir, Validity: 30 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	// forge a current leaf already inside the renewal window, then let
	// ensureLeaf notice and replace it
	stale := *m.current.Load()
	staleLeaf := *stale.Leaf
	staleLeaf.NotAfter = time.Now().Add(time.Minute)
	stale.Leaf = &staleLeaf
	m.current.Store(&stale)

	if err := m.ensureLeaf(); err != nil {
		t.Fatal(err)
	}
	if time.Until(leafOf(t, m).NotAfter) < 5*time.Minute {
		t.Error("near-expiry leaf was not renewed")
	}
}

func TestExtraHostSANs(t *testing.T) {
	dir := t.TempDir()
	m, err := New(Options{Data: dir, ExtraHosts: []string{"nas.lan", "192.168.1.10"}})
	if err != nil {
		t.Fatal(err)
	}
	leaf := leafOf(t, m)
	if err := leaf.VerifyHostname("nas.lan"); err != nil {
		t.Errorf("leaf does not cover extra DNS host: %v", err)
	}
	if err := leaf.VerifyHostname("192.168.1.10"); err != nil {
		t.Errorf("leaf does not cover extra IP host: %v", err)
	}
}

func TestStaticCertNoCA(t *testing.T) {
	// generate a throwaway keypair to feed back as a user-supplied cert
	dir := t.TempDir()
	gen, err := New(Options{Data: dir})
	if err != nil {
		t.Fatal(err)
	}
	certPath := gen.leafCertPath()
	keyPath := gen.leafKeyPath()

	m, err := New(Options{CertFile: certPath, KeyFile: keyPath})
	if err != nil {
		t.Fatal(err)
	}
	if !m.static {
		t.Error("user-supplied cert should be static")
	}
	if m.CACertPath() != "" {
		t.Error("static mode should report no CA path")
	}
	if m.current.Load() == nil {
		t.Error("static mode has no certificate loaded")
	}
}

func TestStaticCertRequiresBoth(t *testing.T) {
	if _, err := New(Options{CertFile: "only-cert.pem"}); err == nil {
		t.Error("expected error when key is missing")
	}
}

func TestTLSConfigServesCurrentLeaf(t *testing.T) {
	dir := t.TempDir()
	host := ""
	m, err := New(Options{Data: dir, Hostname: func() string { return host }})
	if err != nil {
		t.Fatal(err)
	}
	cfg := m.TLSConfig()
	if cfg.MinVersion != tls.VersionTLS12 {
		t.Errorf("MinVersion = %x, want TLS 1.2", cfg.MinVersion)
	}
	got, err := cfg.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if got != m.current.Load() {
		t.Fatal("GetCertificate did not return the current leaf")
	}
	before := got.Leaf.SerialNumber.String()

	// rotating the leaf (here via SAN drift) must be visible to the next
	// handshake through the same config, with no restart
	host = "rotated.example.test"
	if err := m.ensureLeaf(); err != nil {
		t.Fatal(err)
	}
	got2, err := cfg.GetCertificate(&tls.ClientHelloInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if got2.Leaf.SerialNumber.String() == before {
		t.Error("a new handshake still served the old leaf after rotation")
	}
}

func TestNegotiatesHTTP11NotH2(t *testing.T) {
	dir := t.TempDir()
	m, err := New(Options{Data: dir})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", m.TLSConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		conn.(*tls.Conn).Handshake()
		conn.Close()
	}()

	roots := x509.NewCertPool()
	roots.AddCert(m.caCert)
	// the client offers h2 first; the server must still pick http/1.1
	conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
		RootCAs:    roots,
		ServerName: "localhost",
		NextProtos: []string{"h2", "http/1.1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if got := conn.ConnectionState().NegotiatedProtocol; got != "http/1.1" {
		t.Errorf("negotiated %q, want http/1.1 even though the client offered h2", got)
	}
}

func TestStartStopGenerated(t *testing.T) {
	dir := t.TempDir()
	m, err := New(Options{Data: dir})
	if err != nil {
		t.Fatal(err)
	}
	m.Start()
	m.Stop() // the renewal goroutine must observe the stop and exit cleanly
}

func TestStartStopStaticNoop(t *testing.T) {
	dir := t.TempDir()
	gen, err := New(Options{Data: dir})
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(Options{CertFile: gen.leafCertPath(), KeyFile: gen.leafKeyPath()})
	if err != nil {
		t.Fatal(err)
	}
	m.Start() // no ticker in static mode
	m.Stop()  // must not touch the nil stop channel
}

func TestCorruptCARegenerated(t *testing.T) {
	dir := t.TempDir()
	m1, err := New(Options{Data: dir})
	if err != nil {
		t.Fatal(err)
	}
	serial1 := m1.caCert.SerialNumber.String()

	// a corrupt CA on disk is treated as absent and replaced
	caPath := filepath.Join(dir, ".threecchi", "tls", "ca.crt")
	if err := os.WriteFile(caPath, []byte("not a certificate"), 0o644); err != nil {
		t.Fatal(err)
	}
	m2, err := New(Options{Data: dir})
	if err != nil {
		t.Fatal(err)
	}
	if m2.caCert.SerialNumber.String() == serial1 {
		t.Error("corrupt CA was not regenerated")
	}
}
