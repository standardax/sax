package runner

import (
	"encoding/json"
	"net/url"
	"os/exec"
	"strings"
	"testing"
)

// The person's hosts compare as host:port, the port always written: a sign-in host on http's
// port 80 is never matched by an https URL or another port, whatever the case or a trailing dot,
// and a URL carrying a user or password is never on one.
func TestPersonHostsCompareWithTheirPort(t *testing.T) {
	r := &run{spec: Spec{Services: []ServiceSpec{{Name: "OAuth", Image: FakeOAuthImage, Port: 80}, {Name: "idp", Image: FakeOAuthImage, Port: 8443}}}}
	hosts := r.signInHosts()
	if strings.Join(hosts, ",") != "oauth:80,idp:8443" {
		t.Fatalf("signInHosts %q", hosts)
	}
	for u, want := range map[string]bool{
		"http://oauth/authorize":       true,
		"http://OAuth.:80/authorize":   true,
		"https://oauth/authorize":      false, // oauth:443
		"http://oauth:443/authorize":   false,
		"http://oauth:8080/authorize":  false,
		"http://u:p@oauth/authorize":   false,
		"http://idp:8443/x":            true,
		"https://idp:8443/x":           true, // the port the service listens on, whichever scheme
		"https://idp/x":                false,
		"ftp://oauth/x":                false,
		"http://oauth.evil.test/x":     false,
		"http://evil.test/?h=oauth:80": false,
	} {
		if _, got := onSignInHost(u, hosts); got != want {
			t.Errorf("onSignInHost(%q) = %v, want %v", u, got, want)
		}
		if got := len(onHosts([]string{u}, hosts)) == 1; got != want {
			t.Errorf("onHosts(%q) = %v, want %v", u, got, want)
		}
		// (openedTask leaves a URL's user to onSignInHost, which every task goes through.)
		if _, opened := openedTask(u, hosts); opened != want && !strings.Contains(u, "@") {
			t.Errorf("openedTask(%q) = %v, want %v", u, opened, want)
		}
	}
	p, _ := url.Parse("HTTPS://Docs.Example.com.")
	if hostPort(p) != "docs.example.com:443" {
		t.Errorf("hostPort %q", hostPort(p))
	}
}

// person.js compares hosts as the runner does (run with node when it's installed): sign_in_hosts
// as host:port, a CONNECT's host:port, a URL's host with its scheme's port; and takes IPv4-mapped
// loopback as loopback.
func TestPersonJSHosts(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	js := string(personJS)
	start := strings.Index(js, "// The agent chooses some")
	end := strings.Index(js, "function trustCA(")
	if start < 0 || end < start {
		t.Fatal("person.js's host helpers moved: update the test's markers")
	}
	script := "'use strict';\nconst job = JSON.parse(process.env.SAX_PERSON_JOB);\n" + js[start:end] + `
const out = {};
for (const h of JSON.parse(process.env.HOSTS)) out[h] = allowedHost(h.startsWith('CONNECT ') ? h.slice(8) : urlHost(h));
for (const h of JSON.parse(process.env.LOOPS)) out['loop ' + h] = isLoopback(new URL(h).hostname);
console.log(JSON.stringify(out));
`
	want := map[string]bool{
		"http://oauth/authorize": true, "http://OAUTH:80/x": true, "https://oauth/authorize": false, "http://oauth:443/x": false,
		"CONNECT oauth:443": false, "CONNECT oauth:80": true, "CONNECT OAuth.:80": true, "https://idp:8443/": true, "https://idp/": false,
		"loop http://[::ffff:127.0.0.1]:8080/cb": true, "loop http://[::ffff:7f00:1]/cb": true, "loop http://127.0.0.1/cb": true,
		"loop http://[::ffff:a00:1]/cb": false, "loop http://127.evil.test/cb": false,
	}
	var hosts, loops []string
	for k := range want {
		if l, ok := strings.CutPrefix(k, "loop "); ok {
			loops = append(loops, l)
		} else {
			hosts = append(hosts, k)
		}
	}
	jb, _ := json.Marshal(map[string]any{"kind": "authorize", "sign_in_hosts": []string{"oauth:80", "idp:8443"}})
	hb, _ := json.Marshal(hosts)
	lb, _ := json.Marshal(loops)
	cmd := exec.Command(node, "-e", script)
	cmd.Env = []string{"SAX_PERSON_JOB=" + string(jb), "HOSTS=" + string(hb), "LOOPS=" + string(lb)}
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v: %s", err, b)
	}
	var got map[string]bool
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: %v, want %v", k, got[k], w)
		}
	}
}
