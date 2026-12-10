package proxy

import (
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardax/sax/internal/pattern"
)

// A request swapping a refresh token's substitute while token responses note where tokens came
// from never hangs the proxy: swapItems reads the issuers under the read lock it holds, so a writer
// queued behind it (issue) can't block a second read lock inside it.
func TestSwapItemsUnderQueuedWriters(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(4))
	tokenURL := pattern.Spec{Host: "login.example", Path: "/oauth/token"}
	if err := tokenURL.Compile(); err != nil {
		t.Fatal(err)
	}
	s := &secrets{}
	c := &cred{Credential: Credential{TokenURL: &tokenURL}, sub2real: map[string]string{"sub-rt": "real-rt"},
		subField: map[string]string{"sub-rt": "refresh_token"}, issuers: map[string]bool{"auth.example/token": true}}
	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(2)
			go func() {
				defer wg.Done()
				for i := range 20000 {
					// The issuer, the token URL and an endpoint neither names, in turn.
					host, path := [3]string{"auth.example", "login.example", "api.example"}[i%3], [3]string{"/token", "/oauth/token", "/v1"}[i%3]
					s.swapItems([]*cred{c}, "https", host, path, nil)
				}
			}()
			go func() {
				defer wg.Done()
				for range 20000 {
					// issue's write: the field and issuer recorded under the lock.
					s.mu.Lock()
					s.noteIssued(c, "sub-rt", issuance{field: "refresh_token", endpoint: "auth.example/token"})
					s.mu.Unlock()
				}
			}()
		}
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("swapItems and noteIssued deadlocked")
	}
}

// A refresh token's substitute may go in a refresh_token field only at an endpoint that issued its
// tokens or at the credential's token URL; an access token's never.
func TestSwapItemsRefreshPlace(t *testing.T) {
	tokenURL := pattern.Spec{Host: "login.example", Path: "/oauth/token"}
	if err := tokenURL.Compile(); err != nil {
		t.Fatal(err)
	}
	newCred := func() *cred {
		return &cred{
			Credential: Credential{Name: "v", TokenURL: &tokenURL},
			sub2real:   map[string]string{"sub-at": "real-at", "sub-rt": "real-rt"},
			subField:   map[string]string{"sub-at": "access_token", "sub-rt": "refresh_token"},
			issuers:    map[string]bool{"auth.example/token": true},
		}
	}
	for _, c := range []struct {
		name              string
		scheme, host, pth string
		want              bool
	}{
		{"the issuing endpoint", "https", "auth.example", "/token", true},
		{"the issuing endpoint, a dot segment", "https", "auth.example", "/x/../token", true},
		{"the token URL", "https", "login.example", "/oauth/token", true},
		{"another endpoint", "https", "api.example", "/v1/items", false},
		{"no host, though an empty endpoint is an issuer's", "", "", "", false},
	} {
		cr := newCred()
		cr.issuers[pattern.Clean("")] = true
		items := (&secrets{}).swapItems([]*cred{cr}, c.scheme, c.host, c.pth, url.Values{})
		for _, it := range items {
			got := it.placedIn(refreshPlace)
			if want := c.want && it.ph == "sub-rt"; got != want {
				t.Errorf("%s: %s in refresh_token: %v, want %v (places %v)", c.name, it.ph, got, want, it.places)
			}
		}
		if !slices.ContainsFunc(items, func(it swapItem) bool { return it.ph == "sub-at" }) {
			t.Errorf("%s: no access token item", c.name)
		}
	}
}

// A token's field and issuer are recorded under the lock its substitute is minted under: a
// substitute reminted the moment after (remintTainted) carries the refresh field over, so its
// refresh still reaches the issuer.
func TestIssueRecordsTheFieldWithTheSubstitute(t *testing.T) {
	s := newSecrets([]Credential{ccCred(false)})
	c := s.creds[0]
	sub, fresh, err := s.issue(c, "REALREFRESH-0123456789abcdef", issuance{field: "refresh_token", endpoint: "auth.example/token"})
	if err != nil || !fresh {
		t.Fatal(sub, err)
	}
	s.mu.Lock()
	field, issuer := c.subField[sub], c.issuers["auth.example/token"]
	s.mu.Unlock()
	if field != "refresh_token" || !issuer {
		t.Errorf("issued %q: field %q, issuer %v", sub, field, issuer)
	}
}

// A refresh token's JWT substitute reminted when a value in its claims is learned (issuing the next
// token) keeps the refresh field and issuer it was issued with.
func TestIssueFieldSurvivesARemint(t *testing.T) {
	other := "at-" + strings.Repeat("Kc3Vr8Np1D", 4)
	refresh := jwtOf(`{"alg":"RS256","typ":"JWT"}`, `{"sub":"user-1","sid":"`+other+`","exp":1999999999}`)
	s := newSecrets([]Credential{ccCred(false)})
	c := s.creds[0]
	first, _, err := s.issue(c, refresh, issuance{field: "refresh_token", endpoint: "auth.example/token"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.issue(c, other, issuance{field: "access_token", endpoint: "auth.example/token"}); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	now := c.real2sub[refresh]
	field := c.subField[now]
	s.mu.Unlock()
	if now == first || field != "refresh_token" {
		t.Errorf("reminted %v, its field %q", now != first, field)
	}
}
