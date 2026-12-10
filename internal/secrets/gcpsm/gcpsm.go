// Package gcpsm is the Google Secret Manager source (gcpsm://project/name[/version]): versions
// read and added through Secret Manager's REST API with Application Default Credentials. A suite
// links it with the integrations/gcp package, whose init calls Register.
package gcpsm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/gcp"
	"github.com/standardax/sax/internal/secrets"
)

// Register registers the gcpsm:// scheme with the secret sources, once: a second call, concurrent
// or not, does nothing.
func Register() {
	registerMu.Lock()
	defer registerMu.Unlock()
	if !secrets.Registered("gcpsm") {
		secrets.RegisterScheme("gcpsm", secrets.SchemeDef{Check: checkGCPSM, Source: func() secrets.Source { return &SecretManager{} },
			Writable: gcpsmWritable, Canonical: gcpsmCanonical})
	}
}

// registerMu makes Register's check and registration one step.
var registerMu sync.Mutex

var gcpsmRE = regexp.MustCompile(`^gcpsm://([a-z][a-z0-9-]{4,28}[a-z0-9]|[0-9]+)/([A-Za-z0-9_-]{1,255})(/([0-9]+|latest))?$`)

func checkGCPSM(ref string) error {
	if !gcpsmRE.MatchString(ref) {
		return fmt.Errorf("%q: a Secret Manager reference is gcpsm://project/name or gcpsm://project/name/version (a number or latest)", ref)
	}
	return nil
}

// gcpsmCanonical is a Secret Manager reference's one spelling: its latest version is the bare
// name.
func gcpsmCanonical(ref string) string {
	if m := gcpsmRE.FindStringSubmatch(ref); m != nil && m[4] == "latest" {
		return strings.TrimSuffix(ref, "/latest")
	}
	return ref
}

// gcpsmWritable refuses a reference pinned to one version: a new version wouldn't be read.
func gcpsmWritable(ref string) error {
	if m := gcpsmRE.FindStringSubmatch(ref); m != nil && m[4] != "" && m[4] != "latest" {
		return &secrets.ReadOnlyError{Ref: ref, Why: "it names one version, and a new version wouldn't be read"}
	}
	return nil
}

// SecretManager resolves gcpsm:// references through Secret Manager's REST API, with Application
// Default Credentials, the batch's calls in parallel.
type SecretManager struct {
	Endpoint string      // "" for secretmanager.googleapis.com; a stand-in for tests
	Tokens   *gcp.Tokens // nil for the process's
	Client   *http.Client
}

// Scheme is "gcpsm".
func (*SecretManager) Scheme() string { return "gcpsm" }

// client is s.Client, or one with a minute's timeout, either way never following a redirect: a
// 307 or 308 elsewhere would carry a written secret's body (and a reused client's headers) to
// another origin.
func (s *SecretManager) client() *http.Client {
	c := http.Client{Timeout: time.Minute}
	if s.Client != nil {
		c = *s.Client
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// ResolveBatch accesses each secret version in parallel ("latest" when the reference names
// none). Any failed access, a missing secret included, fails the batch.
func (s *SecretManager) ResolveBatch(ctx context.Context, refs []string) (map[string]string, error) {
	out := map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	errs := make([]error, len(refs))
	for i, r := range refs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := s.access(ctx, r)
			if err != nil {
				errs[i] = err
				return
			}
			mu.Lock()
			out[r] = v
			mu.Unlock()
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *SecretManager) access(ctx context.Context, ref string) (string, error) {
	m := gcpsmRE.FindStringSubmatch(ref)
	if m == nil {
		return "", secrets.Check(ref)
	}
	project, name, version := m[1], m[2], m[4]
	if version == "" {
		version = "latest"
	}
	b, err := s.call(ctx, ref, "GET", "/v1/projects/"+url.PathEscape(project)+"/secrets/"+url.PathEscape(name)+
		"/versions/"+url.PathEscape(version)+":access", nil, nil)
	if err != nil {
		return "", err
	}
	var r struct {
		Payload struct {
			Data string `json:"data"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return "", fmt.Errorf("%s: Secret Manager's response isn't JSON", ref)
	}
	v, err := base64.StdEncoding.DecodeString(r.Payload.Data)
	if err != nil {
		return "", fmt.Errorf("%s: Secret Manager's payload isn't base64", ref)
	}
	return string(v), nil
}

// Write stores a new version of the secret (addVersion): the reference names no version, or
// latest, so the next read gets it.
func (s *SecretManager) Write(ctx context.Context, ref, value string) error {
	m := gcpsmRE.FindStringSubmatch(ref)
	if m == nil {
		return secrets.Check(ref)
	}
	if m[4] != "" && m[4] != "latest" {
		return &secrets.ReadOnlyError{Ref: ref, Why: "it names one version, and a new version wouldn't be read"}
	}
	body, _ := json.Marshal(map[string]any{"payload": map[string]string{"data": base64.StdEncoding.EncodeToString([]byte(value))}})
	_, err := s.call(ctx, ref, "POST", "/v1/projects/"+url.PathEscape(m[1])+"/secrets/"+url.PathEscape(m[2])+":addVersion", body, []string{value})
	return err
}

// Preflight reads the secret's metadata (never a version's value): the secret must exist and the
// credentials reach it. Whether they may add a version is known only when one is added. A 403 on
// the metadata passes: reading it needs secretmanager.secrets.get, which the least-privilege
// roles (Secret Manager Secret Accessor and Secret Version Adder) lack, so the write decides.
func (s *SecretManager) Preflight(ctx context.Context, ref string) error {
	m := gcpsmRE.FindStringSubmatch(ref)
	if m == nil {
		return secrets.Check(ref)
	}
	_, err := s.call(ctx, ref, "GET", "/v1/projects/"+url.PathEscape(m[1])+"/secrets/"+url.PathEscape(m[2]), nil, nil)
	if se := (*smError)(nil); errors.As(err, &se) && se.Status == http.StatusForbidden {
		return nil
	}
	return err
}

// smError is Secret Manager's non-2xx answer, its message scrubbed and clipped.
type smError struct {
	Ref     string
	Status  int
	Message string
}

func (e *smError) Error() string {
	return fmt.Sprintf("%s: Secret Manager: HTTP %d %s", e.Ref, e.Status, e.Message)
}

// call makes one Secret Manager API request for ref (path under the endpoint, body nil for none)
// and returns a 2xx answer's body (at most 1 MiB). Any other answer is an *smError, its message
// scrubbed of values (the secrets the request carried), the bearer token and key-shaped text,
// and clipped. Errors never carry the token.
func (s *SecretManager) call(ctx context.Context, ref, method, path string, body []byte, values []string) ([]byte, error) {
	ep := s.Endpoint
	if ep == "" {
		ep = "https://secretmanager.googleapis.com"
	}
	ts := s.Tokens
	if ts == nil {
		ts = gcp.DefaultTokens()
	}
	tok, err := ts.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ref, err)
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(ep, "/")+path, rd)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", ref, secrets.Plain(err))
	}
	req.Header.Set("authorization", "Bearer "+tok)
	if body != nil {
		req.Header.Set("content-type", "application/json")
	}
	resp, err := s.client().Do(req)
	if err != nil {
		// Scrubbed too, though a transport's error names no header: a client's own may.
		return nil, fmt.Errorf("%s: %s", ref, secrets.Scrub(secrets.Plain(err).Error(), []string{tok}))
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("%s: reading Secret Manager's answer: %v", ref, secrets.Plain(err))
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		// Scrubbed of the bearer token it was sent too, key-shaped or not.
		msg := secrets.Scrub(e.Error.Message, append(slices.Clone(values), tok))
		if len(msg) > 300 {
			msg = strings.ToValidUTF8(msg[:300], "") + "…"
		}
		return nil, &smError{Ref: ref, Status: resp.StatusCode, Message: msg}
	}
	return b, nil
}
