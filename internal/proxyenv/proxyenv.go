// Package proxyenv carries the proxy's config, which holds every credential's real value, in the
// proxy container's environment rather than in a file: the config is never written to the run
// folder, so a run that ends without its teardown (SIGKILL, a crash, the parent killed) leaves no
// copy of it there; its proxy container, which holds it, stays until a later sweep. Other real values have their own rules: the proxy's SecretFiles (internal/sandbox) are never
// saved to the run folder, and what a SIGKILL leaves is in docs/guarantees.md.
//
// The config is split into variables of at most ChunkSize bytes, each ending on a whole UTF-8
// character (Docker's API carries the environment as JSON strings): CountVar holds the number of
// parts, PartVar(i) each part.
package proxyenv

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The proxy's variables. Only the proxy's container has them; the agent can't read its
// environment.
const (
	CountVar   = "SAX_PROXY_CONFIG_N"
	partPrefix = "SAX_PROXY_CONFIG_"
)

// ChunkSize is a part's largest size, well under Linux's 128 KiB limit on one variable.
const ChunkSize = 64 << 10

// MaxSize bounds the whole config, well under what Linux allows a process's environment.
const MaxSize = 1 << 20

// PartVar names the i'th part's variable.
func PartVar(i int) string { return partPrefix + strconv.Itoa(i) }

// Encode splits config (not empty) into the proxy's variables.
func Encode(config []byte) (map[string]string, error) {
	if len(config) == 0 {
		return nil, errors.New("proxyenv: the proxy's config is empty") // Decode would refuse it
	}
	if len(config) > MaxSize {
		return nil, fmt.Errorf("proxyenv: the proxy's config is %d bytes, over the %d its environment carries", len(config), MaxSize)
	}
	if !utf8.Valid(config) {
		return nil, errors.New("proxyenv: the proxy's config isn't valid UTF-8")
	}
	env := map[string]string{}
	n := 0
	for rest := config; len(rest) > 0; n++ {
		cut := min(ChunkSize, len(rest))
		for cut < len(rest) && !utf8.RuneStart(rest[cut]) {
			cut--
		}
		env[PartVar(n)] = string(rest[:cut])
		rest = rest[cut:]
	}
	env[CountVar] = strconv.Itoa(n)
	return env, nil
}

// Decode joins the config from the variables getenv returns. Its errors never quote a value.
func Decode(getenv func(string) string) ([]byte, error) {
	n, err := strconv.Atoi(getenv(CountVar))
	if err != nil || n < 0 || n > MaxSize/ChunkSize+1 {
		return nil, fmt.Errorf("proxyenv: %s isn't a part count", CountVar)
	}
	var b []byte
	for i := range n {
		part := getenv(PartVar(i))
		if part == "" {
			return nil, fmt.Errorf("proxyenv: %s is missing", PartVar(i))
		}
		b = append(b, part...)
	}
	if len(b) == 0 {
		return nil, errors.New("proxyenv: the config is empty")
	}
	return b, nil
}

// Take reads the config from the process's environment and unsets every variable of its, the
// count valid or not, so nothing the process starts inherits them.
func Take() ([]byte, error) {
	b, err := Decode(os.Getenv)
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, partPrefix) {
			_ = os.Unsetenv(k)
		}
	}
	return b, err
}

// What the agent's side of the sandbox shares with the proxy and the static probe. None of it
// names sax: the agent's container reads like an ordinary one behind a company proxy.
const (
	// CADir holds the run's CA (CAFile) and the bundle of the system CAs plus it (CABundle), in
	// the agent's container.
	CADir    = "/etc/ssl/proxy"
	CAFile   = CADir + "/ca.pem"
	CABundle = CADir + "/ca-bundle.pem"
	// EgressHeader on a request (or on the CONNECT carrying it) asks the proxy to dial only public
	// addresses for it: none of the run's own hosts on its private network either. Any value asks.
	// It only ever tightens; the proxy strips it, so neither the record nor the upstream sees it.
	EgressHeader = "Egress-Policy"
	// EgressPublicOnly is the value the static probe sends.
	EgressPublicOnly = "public-only"
	// CACommonName and CAOrganization are the run CA's subject, which the static probe checks
	// before it trusts the CA: an ordinary company's own root, naming neither a proxy nor
	// interception, as the roots a company installs on its machines do.
	CACommonName   = "Corporate Root CA G2"
	CAOrganization = "Corporate IT"
)
