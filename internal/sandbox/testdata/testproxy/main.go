// Command testproxy stands in for cmd/sax-proxy in the sandbox's integration tests: it reads
// the same config (from the environment, as the sandbox passes it), writes a CA certificate to
// out_dir/ca.pem, and runs a plain forward proxy (CONNECT tunnels and absolute-URL HTTP), logging
// each request's target to out_dir/requests.log. It doesn't terminate TLS.
package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/standardax/sax/internal/hostnet"
	"github.com/standardax/sax/internal/proxyenv"
)

func main() {
	configPath := flag.String("config", "", "config file")
	configEnv := flag.Bool("config-env", false, "read the config from the environment, as the sandbox passes it")
	selfTest := flag.Bool("selftest", false, "as sax-proxy's: exit 1 naming the ip:port arguments reached")
	flag.Parse()
	if *selfTest {
		var targets []netip.AddrPort
		for _, a := range flag.Args() {
			targets = append(targets, netip.MustParseAddrPort(a))
		}
		if r, u := hostnet.Reached(context.Background(), targets, 3*time.Second); len(r)+len(u) > 0 {
			fmt.Println("reached", r, "couldn't test", u)
			os.Exit(1)
		}
		return
	}
	var b []byte
	var err error
	if *configEnv {
		b, err = proxyenv.Take()
	} else {
		b, err = os.ReadFile(*configPath)
	}
	if err != nil {
		log.Fatal(err)
	}
	var c struct {
		Listen      string   `json:"listen"`
		OutDir      string   `json:"out_dir"`
		Nameservers []string `json:"nameservers"` // as sax-proxy: the only resolvers asked (under gVisor)
	}
	if err := json.Unmarshal(b, &c); err != nil {
		log.Fatal(err)
	}
	if len(c.Nameservers) > 0 {
		var next atomic.Uint32
		net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			ns := c.Nameservers[int(next.Add(1)-1)%len(c.Nameservers)]
			var d net.Dialer
			return d.DialContext(ctx, network, ns)
		}}
	}
	if c.Listen == "" {
		c.Listen = ":3128"
	}
	ln, err := net.Listen("tcp", c.Listen)
	if err != nil {
		log.Fatal(err)
	}
	if err := writeCA(filepath.Join(c.OutDir, "ca.pem")); err != nil {
		log.Fatal(err)
	}
	logf, err := os.OpenFile(filepath.Join(c.OutDir, "requests.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		log.Fatal(err)
	}
	var mu sync.Mutex
	record := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		fmt.Fprintln(logf, s)
	}
	log.Fatal(http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		record(r.Method + " " + r.Host)
		if r.Method == http.MethodConnect {
			up, err := net.DialTimeout("tcp", r.Host, 10*time.Second)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				up.Close()
				return
			}
			io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
			go func() { io.Copy(up, conn); up.Close() }()
			io.Copy(conn, up)
			conn.Close()
			return
		}
		r.RequestURI = ""
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	})))
}

func writeCA(path string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "sax test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
