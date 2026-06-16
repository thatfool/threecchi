// Package tlscert provides the server's TLS certificate: either a
// user-supplied keypair used as-is, or a self-signed CA and a short-lived
// leaf, both persisted under .threecchi/tls. The leaf is rotated on a
// time-driven schedule (a background ticker plus a check at startup).
package tlscert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"log"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultValidity is the leaf certificate lifetime when none is configured.
const DefaultValidity = 45 * 24 * time.Hour

// caValidity is the self-signed CA lifetime. It is long because regenerating
// the CA invalidates every client that trusted it; only the leaf rotates.
const caValidity = 10 * 365 * 24 * time.Hour

// checkInterval is how often the renewal ticker re-evaluates the leaf. Each
// tick re-reads the interface addresses, so an IP change is picked up within
// roughly a day; finer than that buys nothing for this use case.
const checkInterval = 24 * time.Hour

// Options configure a Manager.
type Options struct {
	Data       string        // server data dir; generated material lives under .threecchi/tls
	CertFile   string        // user-supplied cert (PEM); with KeyFile, used as-is
	KeyFile    string        // user-supplied key (PEM)
	Hostname   func() string // configured virtual-hosted-style hostname, "" if none
	ExtraHosts []string      // additional SANs (DNS names or IP literals)
	Validity   time.Duration // leaf lifetime; 0 means DefaultValidity
}

// Manager holds the certificate the server presents and, in generated mode,
// keeps it fresh.
type Manager struct {
	static   bool // user-supplied cert: no CA, no rotation
	dir      string
	hostname func() string
	extra    []string
	validity time.Duration

	caCert *x509.Certificate
	caKey  *ecdsa.PrivateKey

	mu      sync.Mutex // serializes leaf regeneration
	current atomic.Pointer[tls.Certificate]
	stop    chan struct{}
}

// New loads or creates the certificate and returns a Manager ready to serve.
// With CertFile and KeyFile set it loads that keypair and does nothing else;
// otherwise it loads or creates the CA and an initial leaf under
// .threecchi/tls, regenerating the leaf if it is missing, near expiry, or no
// longer covers the desired SANs.
func New(opts Options) (*Manager, error) {
	if opts.CertFile != "" || opts.KeyFile != "" {
		if opts.CertFile == "" || opts.KeyFile == "" {
			return nil, fmt.Errorf("tlscert: both cert and key must be given")
		}
		cert, err := tls.LoadX509KeyPair(opts.CertFile, opts.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("tlscert: load keypair: %w", err)
		}
		m := &Manager{static: true}
		m.current.Store(&cert)
		return m, nil
	}

	validity := opts.Validity
	if validity <= 0 {
		validity = DefaultValidity
	}
	hostname := opts.Hostname
	if hostname == nil {
		hostname = func() string { return "" }
	}
	m := &Manager{
		dir:      filepath.Join(opts.Data, ".threecchi", "tls"),
		hostname: hostname,
		extra:    opts.ExtraHosts,
		validity: validity,
		stop:     make(chan struct{}),
	}
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return nil, err
	}
	if err := m.loadOrCreateCA(); err != nil {
		return nil, err
	}
	// seed from disk so a restart reuses a still-valid leaf, then let
	// ensureLeaf decide whether it needs replacing
	if cert, err := loadLeaf(m.leafCertPath(), m.leafKeyPath()); err == nil {
		m.current.Store(cert)
	}
	if err := m.ensureLeaf(); err != nil {
		return nil, err
	}
	return m, nil
}

// TLSConfig returns a config whose GetCertificate hands out the current leaf,
// so a rotation takes effect on the next handshake without a restart. ALPN is
// pinned to http/1.1 for now (like S3).
func (m *Manager) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return m.current.Load(), nil
		},
	}
}

// Start launches the renewal ticker. It is a no-op for a user-supplied cert,
// which threecchi never rotates.
func (m *Manager) Start() {
	if m.static {
		return
	}
	go func() {
		t := time.NewTicker(checkInterval)
		defer t.Stop()
		for {
			select {
			case <-m.stop:
				return
			case <-t.C:
				if err := m.ensureLeaf(); err != nil {
					log.Printf("tlscert: leaf renewal: %v", err)
				}
			}
		}
	}()
}

// Stop halts the renewal ticker.
func (m *Manager) Stop() {
	if !m.static {
		close(m.stop)
	}
}

// CACertPath is where the CA certificate clients should trust lives, or ""
// for a user-supplied cert (the client already knows how to trust that).
func (m *Manager) CACertPath() string {
	if m.static {
		return ""
	}
	return filepath.Join(m.dir, "ca.crt")
}

func (m *Manager) leafCertPath() string { return filepath.Join(m.dir, "leaf.crt") }
func (m *Manager) leafKeyPath() string  { return filepath.Join(m.dir, "leaf.key") }

// loadOrCreateCA loads the CA from disk, or generates and persists a new one.
func (m *Manager) loadOrCreateCA() error {
	certPath := filepath.Join(m.dir, "ca.crt")
	keyPath := filepath.Join(m.dir, "ca.key")
	if cert, key, err := loadCA(certPath, keyPath); err == nil {
		m.caCert, m.caKey = cert, key
		return nil
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: "threecchi local CA", Organization: []string{"threecchi"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(caValidity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return err
	}
	if err := writeCertPEM(certPath, der); err != nil {
		return err
	}
	if err := writeKeyPEM(keyPath, key); err != nil {
		return err
	}
	m.caCert, m.caKey = cert, key
	return nil
}

// ensureLeaf regenerates the leaf when the current one is absent, near expiry,
// or no longer covers the desired SAN set, and persists the result.
func (m *Manager) ensureLeaf() error {
	m.mu.Lock()
	defer m.mu.Unlock()

	dns, ips := m.desiredSANs()
	if cur := m.current.Load(); cur != nil && cur.Leaf != nil {
		if !m.expiringSoon(cur.Leaf) && sansMatch(cur.Leaf, dns, ips) {
			return nil
		}
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	cn := m.hostname()
	if cn == "" {
		cn = "localhost"
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: cn, Organization: []string{"threecchi"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(m.validity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dns,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, m.caCert, &key.PublicKey, m.caKey)
	if err != nil {
		return err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return err
	}
	// present the leaf and the CA, so a client that trusts the CA gets a
	// complete chain
	cert := &tls.Certificate{
		Certificate: [][]byte{der, m.caCert.Raw},
		PrivateKey:  key,
		Leaf:        leaf,
	}
	if err := writeCertPEM(m.leafCertPath(), der); err != nil {
		return err
	}
	if err := writeKeyPEM(m.leafKeyPath(), key); err != nil {
		return err
	}
	m.current.Store(cert)
	return nil
}

func (m *Manager) expiringSoon(leaf *x509.Certificate) bool {
	return time.Until(leaf.NotAfter) < m.validity/3
}

// desiredSANs is the SAN set the leaf should cover: loopback for local use,
// the configured hostname and its wildcard for virtual-hosted-style requests,
// any operator-supplied extras, and every non-loopback, non-link-local
// interface address so the server is reachable by its own IPs.
func (m *Manager) desiredSANs() (dns []string, ips []net.IP) {
	dns = []string{"localhost"}
	ips = []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback}
	if h := m.hostname(); h != "" {
		dns = append(dns, h, "*."+h)
	}
	for _, host := range m.extra {
		if ip := net.ParseIP(host); ip != nil {
			ips = append(ips, ip)
		} else {
			dns = append(dns, host)
		}
	}
	ips = append(ips, interfaceIPs()...)
	return dedupeStrings(dns), dedupeIPs(ips)
}

// interfaceIPs returns the host's interface addresses, excluding loopback
// (added explicitly) and link-local (needs a zone, useless in a SAN).
func interfaceIPs() []net.IP {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var out []net.IP
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
			continue
		}
		out = append(out, ip)
	}
	return out
}

// sansMatch reports whether leaf already covers exactly the desired SANs, so a
// drift in either direction (new IP, removed hostname) triggers regeneration.
func sansMatch(leaf *x509.Certificate, dns []string, ips []net.IP) bool {
	have := make(map[string]bool, len(leaf.DNSNames)+len(leaf.IPAddresses))
	for _, d := range leaf.DNSNames {
		have["dns:"+d] = true
	}
	for _, ip := range leaf.IPAddresses {
		have["ip:"+ip.String()] = true
	}
	want := make(map[string]bool, len(dns)+len(ips))
	for _, d := range dns {
		want["dns:"+d] = true
	}
	for _, ip := range ips {
		want["ip:"+ip.String()] = true
	}
	if len(have) != len(want) {
		return false
	}
	for k := range want {
		if !have[k] {
			return false
		}
	}
	return true
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func dedupeIPs(in []net.IP) []net.IP {
	seen := make(map[string]bool, len(in))
	var out []net.IP
	for _, ip := range in {
		if k := ip.String(); !seen[k] {
			seen[k] = true
			out = append(out, ip)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		// rand.Reader does not fail in practice; a fixed serial is acceptable
		return big.NewInt(1)
	}
	return n
}

func loadCA(certPath, keyPath string) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, nil, err
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, nil, err
	}
	cb, _ := pem.Decode(certPEM)
	kb, _ := pem.Decode(keyPEM)
	if cb == nil || kb == nil {
		return nil, nil, fmt.Errorf("tlscert: malformed CA PEM")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	keyAny, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
	if err != nil {
		return nil, nil, err
	}
	key, ok := keyAny.(*ecdsa.PrivateKey)
	if !ok {
		return nil, nil, fmt.Errorf("tlscert: CA key is not ECDSA")
	}
	return cert, key, nil
}

func loadLeaf(certPath, keyPath string) (*tls.Certificate, error) {
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, err
	}
	cert.Leaf, err = x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, err
	}
	return &cert, nil
}

func writeCertPEM(path string, der []byte) error {
	b := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return os.WriteFile(path, b, 0o644)
}

func writeKeyPEM(path string, key *ecdsa.PrivateKey) error {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	b := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	return os.WriteFile(path, b, 0o600)
}
