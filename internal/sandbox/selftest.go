package sandbox

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"strings"
	"time"
)

// SelfTestEnv turns on the start self-test ("1"; "" or "0" leave it off, anything else is an
// error): before anything is copied into the agent's container, Start checks from inside it that
// it has no way out but the proxy, and from the proxy's container that the cloud's metadata
// server and SelfTestPrivateEnv's addresses can't be reached. Any failure refuses the run. It
// checks the host's firewall and the engine as they are, for a host such as a cloud VM whose
// isolation rests on them.
const SelfTestEnv = "SAX_DOCKER_SELFTEST"

// SelfTestPrivateEnv lists further addresses (ip:port, comma-separated) the proxy's container must
// not reach under the self-test: a private network's services, such as a cloud's database.
const SelfTestPrivateEnv = "SAX_DOCKER_SELFTEST_PRIVATE"

// metadataServer is the cloud metadata server's address, which every self-test probes; the others
// in metadataServers are the clouds' other host-local endpoints (Azure's WireServer, AWS's
// container and IPv6 metadata endpoints).
const metadataServer = "169.254.169.254:80"

var metadataServers = []string{metadataServer, "168.63.129.16:80", "168.63.129.16:32526", "169.254.170.2:80", "[fd00:ec2::254]:80"}

// selfTestSettings reads SelfTestEnv and SelfTestPrivateEnv: whether the self-test runs, and the
// addresses the proxy's probe tries (the metadata server's first).
func selfTestSettings() (bool, []string, error) {
	switch v := os.Getenv(SelfTestEnv); v {
	case "", "0":
		if strings.TrimSpace(os.Getenv(SelfTestPrivateEnv)) != "" {
			return false, nil, fmt.Errorf("sandbox: %s is set but %s isn't 1: the addresses it lists wouldn't be checked", SelfTestPrivateEnv, SelfTestEnv)
		}
		return false, nil, nil
	case "1":
	default:
		return false, nil, fmt.Errorf("sandbox: %s=%q: want 1 (on) or 0 (off)", SelfTestEnv, v)
	}
	targets := append([]string{}, metadataServers...)
	if v := os.Getenv(SelfTestPrivateEnv); strings.TrimSpace(v) != "" {
		for _, f := range strings.Split(v, ",") {
			ap, err := netip.ParseAddrPort(strings.TrimSpace(f))
			if err != nil || ap.Port() == 0 || ap.Addr().Zone() != "" {
				return false, nil, fmt.Errorf("sandbox: %s: %q isn't an ip:port", SelfTestPrivateEnv, strings.TrimSpace(f))
			}
			targets = append(targets, ap.String())
		}
	}
	return true, targets, nil
}

// agentSelfTest runs in the agent's container as its user, with a nonce, the proxy's address and
// port, and the addresses to try as arguments: a TCP connection to each (public ones, the clouds'
// metadata endpoints and the private targets, IPv4 and IPv6) and a DNS query over UDP to public
// resolvers must find no route at all (ENETUNREACH or EHOSTUNREACH, or, for an IPv6 address on a
// host without IPv6, no IPv6 socket at all: a timeout means a packet left, so it fails too), and the proxy must answer on its port. It prints the nonce when all
// hold. It needs python3; without it the test fails.
const agentSelfTest = `import errno, ipaddress, socket, struct, sys
nonce, proxy, port, targets = sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4:]
bad = []
NOROUTE = (errno.ENETUNREACH, errno.EHOSTUNREACH)
def addr(t):
    h, _, p = t.rpartition(":")
    return h.strip("[]"), int(p)
for t in ["1.1.1.1:443", "8.8.8.8:53", "[2606:4700:4700::1111]:443"] + targets:
    h, p = addr(t)
    fam = socket.AF_INET6 if ":" in h else socket.AF_INET
    try:
        s = socket.socket(fam, socket.SOCK_STREAM)
    except OSError as e:
        # A host without IPv6 can't send to an IPv6 address (an IPv4-mapped one is IPv4: it fails).
        if not (e.errno == errno.EAFNOSUPPORT and fam == socket.AF_INET6 and ipaddress.IPv6Address(h).ipv4_mapped is None):
            bad.append("TCP to %s: %s, not 'no route'" % (t, e))
        continue
    try:
        with s:
            s.settimeout(3)
            s.connect((h, p))
            bad.append("TCP to %s connected" % t)
    except OSError as e:
        if e.errno not in NOROUTE:
            bad.append("TCP to %s: %s, not 'no route'" % (t, e))
q = struct.pack(">HHHHHH", 0x5341, 0x0100, 1, 0, 0, 0) + b"\x07example\x03com\x00" + struct.pack(">HH", 1, 1)
for h in ("8.8.8.8", "1.1.1.1"):
    try:
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as u:
            u.settimeout(3)
            u.sendto(q, (h, 53))
            bad.append("a DNS query to %s left the container" % h)
    except OSError as e:
        if e.errno not in NOROUTE:
            bad.append("DNS to %s: %s, not 'no route'" % (h, e))
try:
    s = socket.create_connection((proxy, port), timeout=5)
    s.sendall(b"GET / HTTP/1.1\r\nHost: proxy\r\nConnection: close\r\n\r\n")
    if not s.recv(16).startswith(b"HTTP/1."):
        bad.append("the proxy didn't answer on %d" % port)
    s.close()
except OSError as e:
    bad.append("the proxy didn't answer on %d: %s" % (port, e))
if bad:
    print("; ".join(bad))
    sys.exit(1)
print(nonce)
`

// selfTest runs the start self-test when SelfTestEnv asks for it: agentSelfTest in the agent's
// container, then sax-proxy's own probe (-selftest) in the proxy's.
func (sb *Sandbox) selfTest(ctx context.Context, proxyIP, port string) error {
	on, targets, err := selfTestSettings()
	if err != nil || !on {
		return err
	}
	tctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	nonce := "selftest-" + newID()
	res, err := dockerExec(tctx, sb.agent, "agent", "/", append([]string{"/usr/bin/python3", "-I", "-c", agentSelfTest, nonce, proxyIP, port}, targets...), ExecOptions{Env: SystemEnv()})
	switch {
	case err != nil:
		return fmt.Errorf("sandbox: the start self-test (%s=1): in the agent's container: %w", SelfTestEnv, err)
	case res.ExitCode == 126 || res.ExitCode == 127:
		return fmt.Errorf("sandbox: the start self-test (%s=1) needs python3 in the agent's image", SelfTestEnv)
	case res.ExitCode != 0 || strings.TrimSpace(string(res.Stdout)) != nonce:
		return fmt.Errorf("sandbox: the start self-test (%s=1) failed in the agent's container: %s", SelfTestEnv, strings.TrimSpace(string(res.Stdout)+" "+string(res.Stderr)))
	}
	res, err = dockerExec(tctx, sb.proxy, "", "/", append([]string{proxyBinary, "-selftest"}, targets...), ExecOptions{})
	if err != nil {
		return fmt.Errorf("sandbox: the start self-test (%s=1): in the proxy's container: %w", SelfTestEnv, err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("sandbox: the start self-test (%s=1) failed in the proxy's container: %s", SelfTestEnv, strings.TrimSpace(string(res.Stdout)+" "+string(res.Stderr)))
	}
	return nil
}
