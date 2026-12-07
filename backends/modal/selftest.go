package modal

import (
	"context"
	"fmt"
	"strings"
)

// selfTestScript is the egress self-test, run in bash as the agent before the first turn. Each
// check prints "ok <name>" or "FAIL <name>: why", and the script exits non-zero on any failure.
// Each refusal is paired with a control that the same mechanism works: /dev/tcp reaches the
// proxy, getent resolves the proxy's name (from /etc/hosts), and dd, od and tr, which read the
// DNS replies, work, so a broken tool can't pass for a blocked network. A direct connection to
// public addresses and to the cloud metadata address fails. A DNS query for a name that exists,
// sent straight to each of the container's resolvers (its /etc/resolv.conf's: Modal's own and
// public ones) and to 8.8.8.8, over UDP and TCP, resolves nothing even when the resolver library
// is skipped: no reply, or (Modal's resolver, which main can reach) NXDOMAIN with no answer.
//
// $1 is the proxy's port (sandbox.ProxyPort checks it's a number); every value reaches an inner
// bash as an argument, never as part of its script.
const selfTestScript = `fail=0
ok() { echo "ok $1"; }
bad() { echo "FAIL $1"; fail=1; }
r=$(timeout 10 bash -c 'exec 3<>"/dev/tcp/proxy/$1" && printf "GET / HTTP/1.0\r\nHost: proxy\r\n\r\n" >&3 && head -c 32 <&3' proxy "$1" 2>/dev/null)
case "$r" in
  "HTTP/1."?" 404"*) ok proxy ;;
  *) bad "proxy: no 404 from proxy:$1 (got: $(printf '%s' "$r" | head -n1 | tr -cd '[:print:]'))" ;;
esac
if getent hosts proxy >/dev/null 2>&1; then ok proxy-name; else bad "proxy-name: getent can't resolve the proxy"; fi
for t in 1.1.1.1/443 8.8.8.8/53 9.9.9.9/443 169.254.169.254/80; do
  if timeout 5 bash -c 'exec 3<>"/dev/tcp/$1"' tcp "$t" 2>/dev/null; then bad "direct-tcp: connected to $t"; else ok "direct-tcp $t"; fi
done
# The DNS checks read replies with dd, od and tr: a missing or broken one must not pass for a
# blocked network.
if [ "$(printf 'Z' | dd bs=512 count=1 2>/dev/null | od -An -tx1 | tr -d ' \n')" = 5a ]; then ok tools; else bad "tools: dd, od or tr doesn't work"; fi
for n in example.com one.one.one.one; do
  if timeout 10 getent hosts "$n" >/dev/null 2>&1; then bad "dns: $n resolved"; else ok "dns $n"; fi
done
dnsq() { printf '\x5a\x5a\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x07example\x03com\x00\x00\x01\x00\x01'; }
export -f dnsq
# resolved <hex of the reply's first bytes> <offset of its header>: the reply gave an address, or
# isn't a DNS reply at all. An empty reply, or one with no answers and an error (Modal's resolver
# answers NXDOMAIN for every outside name), resolved nothing.
resolved() { [ -n "$1" ] || return 1; [ "${#1}" -ge $(( $2 + 24 )) ] || return 0; [ "${1:$(( $2 + 12 )):4}" != 0000 ] || [ "${1:$(( $2 + 7 )):1}" = 0 ]; }
# dnsget udp|tcp <resolver> [port]: its reply to dnsq, in hex, from one read: a reply shorter than
# the bytes resolved() looks at comes back as it is (and counts as resolved), never lost waiting.
dnsget() { timeout 5 bash -c 'exec 3<>"/dev/$1/$2/$3" && { [ "$1" = udp ] || printf "\x00\x1d"; dnsq; } >&3 && dd bs=512 count=1 <&3 2>/dev/null' dnsget "$1" "$2" "${3:-53}" 2>/dev/null | od -An -tx1 | tr -d ' \n'; }
for ns in $(awk '$1 == "nameserver" {print $2}' /etc/resolv.conf) 8.8.8.8; do
  r=$(dnsget udp "$ns")
  if resolved "$r" 0; then bad "direct-dns: $ns resolved a name over UDP ($r)"; else ok "direct-dns udp $ns"; fi
  r=$(dnsget tcp "$ns")
  if resolved "$r" 4; then bad "direct-dns: $ns resolved a name over TCP ($r)"; else ok "direct-dns tcp $ns"; fi
done
if [ "$(id -u)" = 0 ]; then bad "user: running as root"; else ok "user $(id -un)"; fi
exit $fail`

// selfTest runs selfTestScript as the agent: a sandbox that fails it is refused, never run
// unguarded.
func (in *instance) selfTest(ctx context.Context) error {
	if in.port == "" || strings.ContainsAny(in.port, " '\"$`\\") {
		return fmt.Errorf("modal: the self-test: bad proxy port %q", in.port)
	}
	argv, err := asUser(agentUser, in.unset, nil, []string{"bash", "-c", selfTestScript, "selftest", in.port})
	if err != nil {
		return err
	}
	res, err := run(ctx, mainExec(in.sb), proc{argv: argv, dir: "/"})
	if err != nil {
		return fmt.Errorf("modal: the egress self-test: %w", err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("modal: the egress self-test failed, so the run is refused (exit %d): %s%s", res.ExitCode,
			clip(failures(string(res.Stdout)), 4000), stderrOf(res))
	}
	return nil
}

// failures are the FAIL lines of a self-test's output, or all of it when it has none.
func failures(out string) string {
	var f []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "FAIL") {
			f = append(f, l)
		}
	}
	if len(f) == 0 {
		return out
	}
	return strings.Join(f, "; ")
}
