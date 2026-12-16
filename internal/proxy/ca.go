package proxy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/proxyenv"
)

// authority is the per-run CA. Its private key never leaves memory.
type authority struct {
	cert    *x509.Certificate
	key     *ecdsa.PrivateKey
	pem     []byte
	leafKey *ecdsa.PrivateKey // shared by every leaf: minting is then one signature

	mu     sync.Mutex
	leaves map[string]*tls.Certificate
}

// CASubject is the CA's subject, as an ordinary company's own root would read: the agent sees it
// in the bundle it trusts and as every certificate's issuer, so it names neither sax, the run, a
// proxy nor interception.
var CASubject = pkix.Name{CommonName: proxyenv.CACommonName, Organization: []string{proxyenv.CAOrganization}}

func newAuthority() (*authority, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	// Dated as a root a company made a year or two ago, valid for ten years, not as one made for
	// this run: its key never leaves this process's memory, so a long validity widens nothing.
	notBefore := time.Now().Add(-randomDays(caAgeMin, caAgeMax)).Truncate(24 * time.Hour)
	tmpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               CASubject,
		NotBefore:             notBefore,
		NotAfter:              notBefore.AddDate(caYears, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &authority{
		cert:    cert,
		key:     key,
		pem:     pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		leafKey: leafKey,
		leaves:  map[string]*tls.Certificate{},
	}, nil
}

// The CA's age when the run starts, in days (a random one in the range), and its validity in years;
// a leaf's age in days. A leaf is valid leafDays from when it was made out, never past the CA.
const (
	caAgeMin, caAgeMax     = 400, 800
	caYears                = 10
	leafAgeMin, leafAgeMax = 1, 30
	leafDays               = 90
)

// randomDays is a random whole number of days in [lo, hi].
func randomDays(lo, hi int64) time.Duration {
	n, err := rand.Int(rand.Reader, big.NewInt(hi-lo+1))
	if err != nil {
		panic(err)
	}
	return time.Duration(lo+n.Int64()) * 24 * time.Hour
}

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		panic(err)
	}
	return n.Add(n, big.NewInt(1))
}

// maxLeaves bounds the leaf cache: past it, the cache starts again (a leaf is cheap to mint).
const maxLeaves = 1024

// leaf returns a certificate for host (a DNS name or an IP), minting and caching it. It signs
// outside the lock, so one slow mint doesn't hold up every other handshake.
func (a *authority) leaf(host string) (*tls.Certificate, error) {
	host = strings.ToLower(strings.Trim(host, "[]"))
	a.mu.Lock()
	c, ok := a.leaves[host]
	a.mu.Unlock()
	if ok {
		return c, nil
	}
	// Made out some days ago for 90 days, as a site's certificate is, not a moment ago.
	notBefore := time.Now().Add(-randomDays(leafAgeMin, leafAgeMax))
	notAfter := notBefore.Add(leafDays * 24 * time.Hour)
	if notAfter.After(a.cert.NotAfter) {
		notAfter = a.cert.NotAfter
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.cert, &a.leafKey.PublicKey, a.key)
	if err != nil {
		return nil, err
	}
	c = &tls.Certificate{Certificate: [][]byte{der, a.cert.Raw}, PrivateKey: a.leafKey}
	a.mu.Lock()
	defer a.mu.Unlock()
	if have, ok := a.leaves[host]; ok {
		return have, nil // another handshake minted it first
	}
	if len(a.leaves) >= maxLeaves {
		clear(a.leaves)
	}
	a.leaves[host] = c
	return c, nil
}
