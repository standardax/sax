// Package gcp is what sax needs of Google Cloud, with only the standard library: access tokens
// from Application Default Credentials, and a small client for Cloud Storage's JSON API (objects
// with generation preconditions). Run storage, the storage lease and the Secret Manager source use
// it. No token is ever logged, printed or written; errors never carry one.
package gcp

import (
	"cmp"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/standardax/sax/internal/redact"
)

// Scope is the OAuth scope sax asks for: Cloud Storage and Secret Manager are both under it.
const Scope = "https://www.googleapis.com/auth/cloud-platform"

const defaultTokenURL = "https://oauth2.googleapis.com/token"

// Tokens gives access tokens from Application Default Credentials, in this order:
//
//  1. the credentials file: GOOGLE_APPLICATION_CREDENTIALS, else gcloud's well-known
//     application_default_credentials.json. An authorized user's refresh token, or a service
//     account's key (a signed JWT);
//  2. the metadata server, on Google Cloud (GCE_METADATA_HOST, else 169.254.169.254);
//  3. `gcloud auth print-access-token`, as a last resort.
//
// A token is reused until a minute before it expires. The zero value is ready to use; the fields
// are for tests.
type Tokens struct {
	CredFile     string // "" for the ADC search above
	TokenURL     string // "" for Google's; overrides the file's token_uri too
	MetadataHost string // "" for GCE_METADATA_HOST or 169.254.169.254; "-" skips the metadata server
	Gcloud       string // "" for "gcloud"; "-" skips it
	Client       *http.Client

	mu    sync.Mutex // guards tok, exp, via and fetch's creation
	tok   string
	exp   time.Time
	via   string
	fetch chan struct{} // held (one slot) by the one caller fetching; waiters give up with their ctx
}

var defaultTokens = &Tokens{}

// DefaultTokens is the process's token source, shared so a token is fetched once per invocation.
func DefaultTokens() *Tokens { return defaultTokens }

// Via says where the last token came from ("authorized_user", "service_account", "metadata",
// "gcloud"), or "" before one was fetched.
func (t *Tokens) Via() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.via
}

// Token returns an access token. One caller fetches at a time; the others wait for it, each only
// as long as its own context allows.
func (t *Tokens) Token(ctx context.Context) (string, error) {
	t.mu.Lock()
	if t.fetch == nil {
		t.fetch = make(chan struct{}, 1)
	}
	sem := t.fetch
	t.mu.Unlock()
	select {
	case sem <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-sem }()
	t.mu.Lock()
	tok, exp := t.tok, t.exp
	t.mu.Unlock()
	if tok != "" && time.Now().Before(exp.Add(-time.Minute)) {
		return tok, nil
	}
	tok, exp, via, err := t.fetchToken(ctx)
	if err != nil {
		return "", err
	}
	t.mu.Lock()
	t.tok, t.exp, t.via = tok, exp, via
	t.mu.Unlock()
	return tok, nil
}

// invalidate drops the cached token if it's still stale (the one a request was refused with), so
// the next Token fetches another; a token another caller fetched since is kept.
func (t *Tokens) invalidate(stale string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tok == stale {
		t.tok, t.exp = "", time.Time{}
	}
}

// client is the client token requests go through. It never follows a redirect: a token exchange
// re-POSTs the refresh token or signed assertion, which Go would send on to wherever a 307 points.
func (t *Tokens) client() *http.Client {
	return noRedirects(t.Client, time.Minute)
}

// noRedirects is c (a default with timeout when nil), copied, handing back a 3xx instead of
// following it.
func noRedirects(c *http.Client, timeout time.Duration) *http.Client {
	out := http.Client{Timeout: timeout}
	if c != nil {
		out = *c
	}
	out.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &out
}

func (t *Tokens) fetchToken(ctx context.Context) (string, time.Time, string, error) {
	var tried []string
	if path := t.credFile(); path != "" {
		b, err := os.ReadFile(path)
		if err == nil {
			tok, exp, via, err := t.fromFile(ctx, b)
			if err == nil {
				return tok, exp, via, nil
			}
			tried = append(tried, "the credentials file: "+err.Error())
		} else if !errors.Is(err, os.ErrNotExist) || t.CredFile != "" || os.Getenv("GOOGLE_APPLICATION_CREDENTIALS") != "" {
			tried = append(tried, "the credentials file: "+err.Error())
		}
	}
	if t.MetadataHost != "-" {
		tok, exp, err := t.fromMetadata(ctx)
		if err == nil {
			return tok, exp, "metadata", nil
		}
		tried = append(tried, "the metadata server: "+err.Error())
	}
	if t.Gcloud != "-" {
		tok, exp, err := t.fromGcloud(ctx)
		if err == nil {
			return tok, exp, "gcloud", nil
		}
		tried = append(tried, "gcloud: "+err.Error())
	}
	return "", time.Time{}, "", fmt.Errorf("no Google Cloud credentials (Application Default Credentials): %s", strings.Join(tried, "; "))
}

func (t *Tokens) credFile() string {
	if t.CredFile != "" {
		return t.CredFile
	}
	if p := os.Getenv("GOOGLE_APPLICATION_CREDENTIALS"); p != "" {
		return p
	}
	if d := os.Getenv("CLOUDSDK_CONFIG"); d != "" {
		return filepath.Join(d, "application_default_credentials.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "gcloud", "application_default_credentials.json")
}

type credFile struct {
	Type         string `json:"type"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	RefreshToken string `json:"refresh_token"`
	ClientEmail  string `json:"client_email"`
	PrivateKey   string `json:"private_key"`
	PrivateKeyID string `json:"private_key_id"`
	TokenURI     string `json:"token_uri"`
}

func (t *Tokens) fromFile(ctx context.Context, b []byte) (string, time.Time, string, error) {
	var c credFile
	if err := json.Unmarshal(b, &c); err != nil {
		return "", time.Time{}, "", errors.New("not JSON")
	}
	tokenURL := cmp.Or(t.TokenURL, c.TokenURI, defaultTokenURL)
	if t.TokenURL == "" && c.TokenURI != "" {
		// The signed assertion goes there: only over HTTPS.
		if u, err := url.Parse(c.TokenURI); err != nil || u.Host == "" || (u.Scheme != "https" && !(u.Scheme == "http" && loopback(u.Hostname()))) {
			return "", time.Time{}, "", fmt.Errorf("the credentials file's token_uri %q isn't an HTTPS URL (plain HTTP only to this machine)", c.TokenURI)
		}
	}
	switch c.Type {
	case "authorized_user":
		if c.RefreshToken == "" || c.ClientID == "" {
			return "", time.Time{}, "", errors.New("an authorized_user file without a refresh token")
		}
		tok, exp, err := t.exchange(ctx, cmp.Or(t.TokenURL, defaultTokenURL), url.Values{
			"grant_type":    {"refresh_token"},
			"client_id":     {c.ClientID},
			"client_secret": {c.ClientSecret},
			"refresh_token": {c.RefreshToken},
		})
		return tok, exp, "authorized_user", err
	case "service_account":
		assertion, err := signJWT(c, tokenURL, time.Now())
		if err != nil {
			return "", time.Time{}, "", err
		}
		tok, exp, err := t.exchange(ctx, tokenURL, url.Values{
			"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
			"assertion":  {assertion},
		})
		return tok, exp, "service_account", err
	default:
		return "", time.Time{}, "", fmt.Errorf("credentials of type %q aren't supported (authorized_user and service_account are)", c.Type)
	}
}

// loopback reports whether host is this machine (a stand-in's token endpoint in tests).
func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// signJWT is a service account's signed assertion for the token endpoint (RS256).
func signJWT(c credFile, aud string, now time.Time) (string, error) {
	block, _ := pem.Decode([]byte(c.PrivateKey))
	if block == nil {
		return "", errors.New("the service account's private key isn't PEM")
	}
	var key *rsa.PrivateKey
	if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return "", errors.New("the service account's private key isn't RSA")
		}
		key = rk
	} else if rk, err2 := x509.ParsePKCS1PrivateKey(block.Bytes); err2 == nil {
		key = rk
	} else {
		return "", errors.New("the service account's private key can't be read")
	}
	enc := base64.RawURLEncoding
	hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": c.PrivateKeyID})
	claims, _ := json.Marshal(map[string]any{
		"iss": c.ClientEmail, "scope": Scope, "aud": aud,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	signing := enc.EncodeToString(hdr) + "." + enc.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

// exchange posts a token request and reads {access_token, expires_in}.
func (t *Tokens) exchange(ctx context.Context, tokenURL string, form url.Values) (string, time.Time, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("content-type", "application/x-www-form-urlencoded")
	var posted []string
	for _, k := range []string{"refresh_token", "client_secret", "assertion"} {
		if v := form.Get(k); v != "" {
			posted = append(posted, v)
		}
	}
	return t.readToken(req, posted...)
}

// readToken sends a token request and reads its answer. posted are the secret values the request
// carried: an error message never echoes them (or anything key-shaped), and is clipped.
func (t *Tokens) readToken(req *http.Request, posted ...string) (string, time.Time, error) {
	resp, err := t.client().Do(req)
	if err != nil {
		return "", time.Time{}, plainErr(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", time.Time{}, fmt.Errorf("reading the token response: %v", plainErr(err))
	}
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
			Desc  string `json:"error_description"`
		}
		_ = json.Unmarshal(b, &e)
		return "", time.Time{}, fmt.Errorf("HTTP %d %s", resp.StatusCode, scrubMessage(strings.TrimSpace(e.Error+" "+e.Desc), posted))
	}
	var tr struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(b, &tr); err != nil || tr.AccessToken == "" {
		return "", time.Time{}, errors.New("the token response has no access_token")
	}
	if tr.ExpiresIn <= 0 {
		tr.ExpiresIn = 300
	}
	return tr.AccessToken, time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second), nil
}

func (t *Tokens) fromMetadata(ctx context.Context) (string, time.Time, error) {
	host := cmp.Or(t.MetadataHost, os.Getenv("GCE_METADATA_HOST"), "169.254.169.254")
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", "http://"+host+"/computeMetadata/v1/instance/service-accounts/default/token", nil)
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Metadata-Flavor", "Google")
	return t.readToken(req)
}

func (t *Tokens) fromGcloud(ctx context.Context) (string, time.Time, error) {
	bin := cmp.Or(t.Gcloud, "gcloud")
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "auth", "print-access-token")
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", time.Time{}, fmt.Errorf("exit %d", ee.ExitCode())
		}
		return "", time.Time{}, plainErr(err)
	}
	tok := strings.TrimSpace(string(out))
	if tok == "" || strings.ContainsAny(tok, " \n") {
		return "", time.Time{}, errors.New("no token in its output")
	}
	// gcloud doesn't say when it expires; its tokens last an hour, so reuse it for a while only.
	return tok, time.Now().Add(15 * time.Minute), nil
}

// plainErr drops a *url.Error's URL and method: what failed is enough.
func plainErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// scrubMessage is a token endpoint's error text with the posted secrets and anything key-shaped
// redacted, clipped to 300 bytes.
func scrubMessage(msg string, posted []string) string {
	msg = redact.Strings(posted, redact.Redacted, redact.Options{KeyShaped: true}).String(msg)
	if len(msg) > 300 {
		msg = strings.ToValidUTF8(msg[:300], "") + "…"
	}
	return msg
}
