package runner

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/sandbox"
)

// The registry pre-flight: before the agent's first turn, the runner checks through the proxy, as
// the agent would reach them, that the package registries the case needs answer, and records each
// check (rec.Record.Preflight). A registry that doesn't answer is the environment's fault, not the
// agent's: the run is incomplete, with the reason, and the agent never starts.

// Registry is a package registry the pre-flight knows by name: the URL it fetches, and the
// commands whose presence in the image makes the check a default.
type Registry struct {
	URL   string
	Tools []string
}

// Registries are the registries Spec.Registries may name.
var Registries = map[string]Registry{
	"npm":  {URL: "https://registry.npmjs.org/-/ping", Tools: []string{"npm"}},
	"pypi": {URL: "https://pypi.org/simple/pip/", Tools: []string{"pip3", "pip"}},
}

// NoRegistries, alone in Spec.Registries, checks none.
const NoRegistries = "none"

// The pre-flight's tries per registry, each with its own limit, and the pause between them.
var (
	preflightTries   = 3
	preflightTimeout = 20 * time.Second
	preflightPause   = 2 * time.Second
)

// CheckPorts refuses a World.Ports entry the proxy can't take: outside 54-65535 (the proxy runs
// unprivileged, allowed ports from 53 up, and 53 is DNS's), repeated, or 80, 443 or the explicit
// proxy's 3128.
func CheckPorts(ports []int) error {
	seen := map[int]bool{53: true, 80: true, 443: true, 3128: true}
	for _, p := range ports {
		if p < 53 || p > 65535 || seen[p] {
			return fmt.Errorf("Ports: %d: want a port from 54 to 65535, once, and not 80, 443 or 3128", p)
		}
		seen[p] = true
	}
	return nil
}

// CheckRegistries refuses a Spec.Registries entry that's neither a known name, an http(s) URL nor
// NoRegistries alone.
func CheckRegistries(names []string) error {
	for _, n := range names {
		switch {
		case n == NoRegistries:
			if len(names) > 1 {
				return fmt.Errorf("Registries: %q checks none, so it stands alone", NoRegistries)
			}
		case strings.HasPrefix(n, "https://") || strings.HasPrefix(n, "http://"):
			if strings.ContainsAny(n, " \t\r\n") {
				return fmt.Errorf("Registries: the URL %q holds a space", n)
			}
		default:
			if _, ok := Registries[n]; !ok {
				return fmt.Errorf("Registries: unknown registry %q (want npm, pypi, an http(s) URL or %q)", n, NoRegistries)
			}
		}
	}
	return nil
}

// toolProbe prints which of the commands the pre-flight cares about the image has, one a line:
// a fixed script, nothing interpolated.
var toolProbe = []string{"sh", "-c", `for t in curl npm pip3 pip; do command -v "$t" >/dev/null 2>&1 && echo "$t"; done`}

// curlArgv fetches url once, through the agent's proxy settings, printing only the HTTP status.
func curlArgv(url string) []string {
	return []string{"curl", "-g", "-sS", "-o", "/dev/null", "-w", "%{http_code}", "--max-time",
		strconv.Itoa(int(preflightTimeout / time.Second)), "--", url}
}

// registryFault is preflight's error when a registry didn't answer, through a proxy and a sandbox
// that worked: the run's own environment's fault (rec.IncompleteRegistry), not every run's.
type registryFault struct{ msg string }

func (e *registryFault) Error() string { return e.msg }

// curlExecFailed is fetch's curl exit when the sandbox couldn't run curl at all.
const curlExecFailed = -1

// registryCurlExits are curl's exits that say the registry, reached through a working proxy,
// didn't answer whole: 18 (its answer was cut short), 28 (it timed out), 52 (an empty reply) and
// 56 (the connection failed once made, as when the proxy refuses a CONNECT for want of the
// registry). Curl's other failures may be the run's own sandbox, image or proxy (5 and 7: the
// proxy's name didn't resolve or it refused the connection; 6: the name was resolved without the
// proxy; 35 and 60: TLS with the proxy failed; 2 and 3: curl or the URL; 126 and up: curl couldn't
// run or was killed), so they aren't taken for the registry's.
var registryCurlExits = []int{18, 28, 52, 56}

// unanswered reports whether a failed check, whose last curl exited exit, may be the registry's
// fault alone: an HTTP error status through the proxy, or one of registryCurlExits. The proxy's
// record must still show it reached the registry (preflightSeen).
func unanswered(c rec.RegistryCheck, exit int) bool {
	switch {
	case c.OK || exit == curlExecFailed:
		return false
	case exit == 0:
		return c.Status >= 400
	}
	return slices.Contains(registryCurlExits, exit)
}

// preflightSeen reports whether the proxy's record shows every failed pre-flight check reached it
// and was sent on: a request to the check's host, none of them blocked by a guard or refused by sax
// itself (its egress filter, a cap, a scope). A check the proxy never saw (a hung or dead proxy,
// curl timing out on its way there) or one the proxy answered itself isn't the registry's fault.
func preflightSeen(checks []rec.RegistryCheck, reqs []rec.Request) bool {
	for _, c := range checks {
		if c.OK {
			continue
		}
		host := hostOf(c.URL)
		seen := false
		for _, q := range reqs {
			if host == "" || hostOf(q.URL) != host {
				continue
			}
			if q.Blocked != "" || q.Refused != "" {
				return false
			}
			seen = true
		}
		if !seen {
			return false
		}
	}
	return true
}

// hostOf is a URL's host name, lower case, "" when it has none.
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// fetch tries one registry up to preflightTries times, until it answers 2xx or 3xx, and returns
// the last try's curl exit (curlExecFailed when the sandbox couldn't run it).
func (r *run) fetch(sb sandbox.Instance, name, url string) (rec.RegistryCheck, int) {
	c := rec.RegistryCheck{Registry: name, URL: url}
	for try := 1; ; try++ {
		res, err := sb.Exec(r.ctx, curlArgv(url), sandbox.ExecOptions{})
		out := strings.TrimSpace(string(res.Stdout))
		c.Status, _ = strconv.Atoi(out)
		exit := res.ExitCode
		switch {
		case err != nil:
			c.Error, exit = err.Error(), curlExecFailed
		case res.ExitCode == 0 && c.Status >= 200 && c.Status < 400:
			c.OK, c.Error = true, ""
			return c, exit
		default:
			c.Error = strings.Join(strings.Fields(string(res.Stderr)), " ")
			if c.Error == "" {
				c.Error = fmt.Sprintf("status %d", c.Status)
				if c.Status == 0 {
					c.Error = fmt.Sprintf("curl exit %d", res.ExitCode)
				}
			}
		}
		if try >= preflightTries || r.ctx.Err() != nil {
			return c, exit
		}
		select {
		case <-time.After(preflightPause):
		case <-r.ctx.Done():
			return c, exit
		}
	}
}

// preflight runs the registry pre-flight in sb, records it, and returns an error naming the
// environment fault when a registry didn't answer. It's skipped for sax fix's replays (the cassette
// answers, not the registry) and with NoRegistries.
func (r *run) preflight(sb sandbox.Instance) error {
	names := r.spec.Registries
	if r.spec.Replay != nil || len(names) == 1 && names[0] == NoRegistries {
		return nil
	}
	if err := CheckRegistries(names); err != nil {
		return err
	}
	res, err := sb.Exec(r.ctx, toolProbe, sandbox.ExecOptions{})
	if err != nil {
		return fmt.Errorf("environment: the registry pre-flight couldn't run: %v", err)
	}
	have := map[string]bool{}
	for _, t := range strings.Fields(string(res.Stdout)) {
		have[t] = true
	}
	named := len(names) > 0
	if !named {
		names = []string{"npm", "pypi"} // each only when the image has its tool
	}
	type check struct{ name, url string }
	var checks []check
	for _, n := range names {
		reg, known := Registries[n]
		switch {
		case !known:
			checks = append(checks, check{n, n})
		case named || slices.ContainsFunc(reg.Tools, func(t string) bool { return have[t] }):
			checks = append(checks, check{n, reg.URL})
		}
	}
	if len(checks) == 0 {
		return nil
	}
	if !have["curl"] {
		if named {
			return fmt.Errorf("environment: the registry pre-flight needs curl, which the image lacks")
		}
		r.notes = append(r.notes, "registry pre-flight skipped: the image has no curl")
		return nil
	}
	got := make([]rec.RegistryCheck, 0, len(checks))
	exits := make([]int, 0, len(checks))
	for _, c := range checks {
		check, exit := r.fetch(sb, c.name, c.url)
		got, exits = append(got, check), append(exits, exit)
	}
	r.rec.Preflight = got
	// Every failed check is read before one is reported: a registry's fault is reported as one only
	// when no other check failed for the sandbox, the proxy or an interruption.
	var failed error
	fault := r.ctx.Err() == nil
	for i, c := range got {
		switch {
		case c.OK:
			continue
		case exits[i] == curlExecFailed:
			// The sandbox, not the registry: as when the tool probe can't run.
			return fmt.Errorf("environment: the registry pre-flight couldn't run: %s", c.Error)
		}
		if failed == nil {
			failed = fmt.Errorf("environment: the %s registry (%s) didn't answer through the proxy before the first turn: %s; the agent wasn't started", c.Registry, c.URL, c.Error)
		}
		fault = fault && unanswered(c, exits[i])
	}
	if failed != nil && fault {
		return &registryFault{msg: failed.Error()}
	}
	return failed // nil, or maybe the sandbox's or the proxy's fault, or interrupted: it stops what follows
}
