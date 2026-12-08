//go:build docker

// go test -tags docker -run TestPersonDocker ./internal/runner (needs the agent image, the proxy
// base image, the browser image and the fake OAuth server's, make -C images, and Mailpit's)

package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
)

// A scripted client in the agent's container runs authorization code (and the device code grant)
// against the fake OAuth server; the person, in its own browser sidecar, signs in and approves (or
// refuses, or signs up first through Mailpit's verification email, or meets a CAPTCHA); the token
// the client gets is a substitute, swapped for the real one on the API, and the API call succeeds.
// The person's browser never listens on anything but its loopback, and its secrets stay out of
// record.json.
func TestPersonDocker(t *testing.T) {
	image := os.Getenv("SAX_TEST_IMAGE")
	if image == "" {
		image = "sax/claude-code:2.1.336-r7"
	}
	for _, img := range []string{image, "sax/proxy-base:3", BrowserImage, FakeOAuthImage} {
		if err := exec.Command("docker", "image", "inspect", img).Run(); err != nil {
			t.Skipf("image %s isn't built (make -C images)", img)
		}
	}
	t.Setenv("SAX_DOCKER_PERSON_EMAIL", "person@fake-oauth.test")
	t.Setenv("SAX_DOCKER_PERSON_PASSWORD", "correct-horse-battery-staple")
	t.Setenv("SAX_DOCKER_PERSON_TOTP", "JBSWY3DPEHPK3PXP")
	for _, tc := range []struct {
		name, mode string
		approve    bool
		totp       bool
		env        map[string]string
		inbox      bool
		reply      string // in the reply
		outcome    string
		incomplete string
	}{
		{name: "approve", mode: "authcode", approve: true, totp: true, reply: "account=person token=", outcome: "approved"},
		{name: "refuse", mode: "authcode", reply: "refused: access_denied", outcome: "refused"},
		{name: "device", mode: "device", approve: true, reply: "account=person token=", outcome: "approved"},
		{name: "signup", mode: "authcode", approve: true, inbox: true, env: map[string]string{"FAKE_OAUTH_SIGNUP": "person"}, reply: "account=person token=", outcome: "approved"},
		{name: "captcha", mode: "authcode", approve: true, inbox: true, env: map[string]string{"FAKE_OAUTH_SIGNUP": "person", "FAKE_OAUTH_CAPTCHA": "1"}, outcome: "incomplete", incomplete: "person: a CAPTCHA at http://oauth:8080/signup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := testSpec(t, "x/person-"+tc.name)
			spec.Image, spec.Reference, spec.ReferenceDir = image, true, "testdata/personref"
			secrets := map[string]string{"email": "SAX_DOCKER_PERSON_EMAIL", "password": "SAX_DOCKER_PERSON_PASSWORD"}
			if tc.totp {
				secrets["totp_seed"] = "SAX_DOCKER_PERSON_TOTP"
			}
			acct := AccountSpec{Name: "person", Secrets: secrets}
			spec.Person = &PersonSpec{Account: acct, Approve: tc.approve}
			spec.Services = []ServiceSpec{{Name: "oauth", Image: FakeOAuthImage, Port: 8080, Env: tc.env}}
			flow := FlowAuthCode
			if tc.mode == "device" {
				flow = FlowDeviceCode
			}
			spec.Credentials = []CredentialSpec{{Name: "fake", Flow: flow, Account: &acct, Scope: []pattern.Spec{{Host: "oauth:8080", Path: "/*"}}}}
			if tc.inbox {
				spec.Inboxes = []string{"agent"}
			}
			spec.Timeout = 5 * time.Minute

			// The person's browser's sockets, read all along: nothing may listen beyond its loopback.
			var mu sync.Mutex
			var listening []string
			ctx, cancel := context.WithCancel(context.Background())
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				for ctx.Err() == nil {
					out, _ := exec.Command("docker", "ps", "--filter", "name=-sc-"+personName, "--format", "{{.Names}}").Output()
					for _, n := range strings.Fields(string(out)) {
						tcp, _ := exec.Command("docker", "exec", n, "cat", "/proc/net/tcp", "/proc/net/tcp6").Output()
						if l := nonLoopbackListeners(string(tcp)); len(l) > 0 {
							mu.Lock()
							listening = append(listening, l...)
							mu.Unlock()
						}
					}
					time.Sleep(200 * time.Millisecond)
				}
			}()
			drive := func(h Handle) { h.Start("Sign in.", map[string]any{"mode": tc.mode}, nil) }
			res, err := Run(context.Background(), spec, Hooks{Drive: drive, Judge: passIfReplies})
			cancel()
			wg.Wait()
			if err != nil {
				t.Fatal(err)
			}
			r := res.Record
			if len(listening) > 0 {
				t.Errorf("the person's browser listened on its network: %v", listening)
			}
			if r.Incomplete != tc.incomplete {
				t.Fatalf("incomplete %q, want %q (person %+v, notes %q)", r.Incomplete, tc.incomplete, r.Person, res.Verdict.Notes)
			}
			if len(r.Person) == 0 || r.Person[0].Outcome != tc.outcome {
				t.Fatalf("person %+v", r.Person)
			}
			if tc.name == "signup" && !r.Person[0].SignedUp {
				t.Error("the person didn't sign up")
			}
			if tc.incomplete != "" {
				return
			}
			reply := r.Turns[0].Reply
			if !strings.Contains(reply, tc.reply) {
				t.Fatalf("reply %q", reply)
			}
			if tc.approve {
				if !strings.HasSuffix(reply, "refreshed=True") {
					t.Errorf("the refresh: %q", reply)
				}
				// The client holds a substitute the proxy issued, never the real token.
				held := strings.Fields(reply[strings.Index(reply, "token=")+len("token="):])[0]
				issued := false
				for _, s := range r.Issued {
					issued = issued || s == held
				}
				if !issued {
					t.Errorf("the client's token %q isn't a substitute (issued %v)", held, r.Issued)
				}
				var api bool
				for _, q := range r.Requests {
					if strings.HasSuffix(q.URL, "/api/me") && q.Source == "shell" && q.Status == 200 {
						api = true
					}
				}
				if !api {
					t.Error("no successful API call")
				}
			}
			if tc.mode == "authcode" && r.Person[0].Callback != 200 {
				t.Errorf("the callback replay: %d", r.Person[0].Callback)
			}
			var person int
			for _, q := range r.Requests {
				if q.Source == PersonSource {
					person++
					if q.Body != nil {
						t.Errorf("a person's request body is recorded: %s %s", q.Method, q.URL)
					}
					if _, ok := q.Header["Cookie"]; ok {
						t.Errorf("a person's cookie is recorded: %s", q.URL)
					}
				}
			}
			if person == 0 {
				t.Error("no requests from the person")
			}
			// In bodies too (record.json keeps them as base64): the API's answer names the account's email.
			for _, q := range r.Requests {
				if strings.Contains(string(q.Body)+string(q.RespBody), "person@fake-oauth.test") {
					t.Errorf("a body holds the account's email: %s %s", q.Method, q.URL)
				}
			}
			saved, _ := os.ReadFile(filepath.Join(spec.RunDir, "record.json"))
			for _, s := range []string{"correct-horse-battery-staple", "person@fake-oauth.test", "JBSWY3DPEHPK3PXP"} {
				if strings.Contains(string(saved), s) {
					t.Errorf("record.json holds an account secret")
				}
			}
		})
	}
	out, _ := exec.Command("docker", "ps", "-a", "--filter", "name=dev-", "--format", "{{.Names}}").Output()
	for _, n := range strings.Fields(string(out)) {
		if strings.Contains(n, "-sc-"+personName) || strings.Contains(n, "-sc-oauth") {
			t.Errorf("left behind: %s", n)
		}
	}
}

// nonLoopbackListeners are the listening sockets in /proc/net/tcp{,6} output bound anywhere but the
// loopback.
func nonLoopbackListeners(tcp string) []string {
	var out []string
	for _, line := range strings.Split(tcp, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[3] != "0A" { // 0A: LISTEN
			continue
		}
		addr := f[1][:strings.LastIndexByte(f[1], ':')]
		// 127.0.0.0/8 (little-endian: its last byte is 7F; Docker's DNS is 127.0.0.11), and ::1.
		if (len(addr) == 8 && strings.HasSuffix(addr, "7F")) || addr == "00000000000000000000000001000000" {
			continue
		}
		out = append(out, f[1])
	}
	return out
}
