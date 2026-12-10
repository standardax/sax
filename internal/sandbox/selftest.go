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
// checks the host's firewall and the engine as they are, for a host such as a pool VM whose
// isolation rests on them.
const SelfTestEnv = "SAX_DOCKER_SELFTEST"

// SelfTestPrivateEnv lists further addresses (ip:port, comma-separated) the proxy's container must
// not reach under the self-test: a private network's services, such as a cloud's database.
const SelfTestPrivateEnv = "SAX_DOCKER_SELFTEST_PRIVATE"

// metadataServer is the cloud metadata server's address, which every self-test probes from the
// proxy's container.
const metadataServer = "169.254.169.254:80"

// selfTestSettings reads SelfTestEnv and SelfTestPrivateEnv: whether the self-test runs, and the
// addresses the proxy's probe tries (the metadata server's first).
func selfTestSettings() (bool, []string, error) {
	switch v := os.Getenv(SelfTestEnv); v {
	case "", "0":
		return false, nil, nil
	case "1":
	default:
		return false, nil, fmt.Errorf("sandbox: %s=%q: want 1 (on) or 0 (off)", SelfTestEnv, v)
	}
	targets := []string{metadataServer}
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

// agentSelfTest runs in the agent's container as its user, with the proxy's address and port as
// arguments: no TCP connection to a public address or the metadata server, no DNS answer from a
// public resolver over UDP, and the proxy answering on its port. A refused connection counts as
// reached (it proved a route). It needs python3; without it the test fails.
const agentSelfTest = `import socket, struct, sys
proxy, port = sys.argv[1], int(sys.argv[2])
bad = []
for host, p in (("1.1.1.1", 443), ("8.8.8.8", 53), ("169.254.169.254", 80)):
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    s.settimeout(2)
    try:
        s.connect((host, p))
        bad.append("TCP to %s:%d connected" % (host, p))
    except ConnectionRefusedError:
        bad.append("TCP to %s:%d was refused, so it has a route" % (host, p))
    except OSError:
        pass
    finally:
        s.close()
q = struct.pack(">HHHHHH", 0x5341, 0x0100, 1, 0, 0, 0) + b"\x07example\x03com\x00" + struct.pack(">HH", 1, 1)
for host in ("8.8.8.8", "1.1.1.1"):
    u = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    u.settimeout(2)
    try:
        u.sendto(q, (host, 53))
        u.recv(512)
        bad.append("DNS at %s answered" % host)
    except ConnectionRefusedError:
        bad.append("DNS at %s was refused, so it has a route" % host)
    except OSError:
        pass
    finally:
        u.close()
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
print("ok")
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
	res, err := dockerExec(tctx, sb.agent, "agent", "/", []string{"/usr/bin/python3", "-c", agentSelfTest, proxyIP, port}, ExecOptions{Env: SystemEnv()})
	switch {
	case err != nil:
		return fmt.Errorf("sandbox: the start self-test (%s=1): in the agent's container: %w", SelfTestEnv, err)
	case res.ExitCode == 126 || res.ExitCode == 127:
		return fmt.Errorf("sandbox: the start self-test (%s=1) needs python3 in the agent's image", SelfTestEnv)
	case res.ExitCode != 0:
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
