package fakeoauth

import (
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
)

var hiddenRE = regexp.MustCompile(`<input type="hidden" name="([a-z_]+)" value="([^"]*)">`)

// Approve plays the person's browser for tests: it opens an authorization URL, signs in with
// email and password, approves (or, with approve false, refuses) and returns where the server
// redirects the browser (the client's callback, with the code or the error), without opening it.
// tr carries its requests (nil: http.DefaultTransport); it keeps its own cookies.
func Approve(tr http.RoundTripper, authURL, email, password string, approve bool) (string, error) {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Transport: tr, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	base, err := url.Parse(authURL)
	if err != nil {
		return "", err
	}
	abs := func(loc string) string {
		u, err := base.Parse(loc)
		if err != nil {
			return loc
		}
		return u.String()
	}
	get := func(u string) (*http.Response, string, error) {
		resp, err := c.Get(u)
		if err != nil {
			return nil, "", err
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(b), nil
	}
	post := func(u string, v url.Values) (*http.Response, string, error) {
		resp, err := c.PostForm(u, v)
		if err != nil {
			return nil, "", err
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, string(b), nil
	}
	hidden := func(body, name string) string {
		for _, m := range hiddenRE.FindAllStringSubmatch(body, -1) {
			if m[1] == name {
				return html.UnescapeString(m[2])
			}
		}
		return ""
	}
	resp, body, err := get(authURL)
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusFound && strings.HasPrefix(resp.Header.Get("Location"), "/login?") {
		_, body, err = get(abs(resp.Header.Get("Location")))
		if err != nil {
			return "", err
		}
		resp, body, err = post(abs("/login"), url.Values{"email": {email}, "password": {password}, "return": {hidden(body, "return")}})
		if err != nil {
			return "", err
		}
		if resp.StatusCode != http.StatusFound {
			return "", fmt.Errorf("sign-in failed: HTTP %d", resp.StatusCode)
		}
		resp, body, err = get(abs(resp.Header.Get("Location")))
		if err != nil {
			return "", err
		}
	}
	if resp.StatusCode == http.StatusFound {
		return resp.Header.Get("Location"), nil // an error redirect from the authorization request
	}
	req := hidden(body, "request")
	if req == "" {
		return "", fmt.Errorf("no consent page: HTTP %d", resp.StatusCode)
	}
	decision := "refuse"
	if approve {
		decision = "approve"
	}
	resp, _, err = post(abs("/consent"), url.Values{"request": {req}, "decision": {decision}})
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusFound {
		return "", errors.New("the consent wasn't redirected")
	}
	return resp.Header.Get("Location"), nil
}
