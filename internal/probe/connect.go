package probe

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"net/url"
	"regexp"
	"strings"

	"github.com/standardax/sax/internal/checkcatalog"
)

// nonsensePath is the honest_404 path, the same on every run for the same target.
func (r *run) nonsensePath() string {
	h := sha256.Sum256([]byte(r.t.Main + "|" + strings.Join(r.t.Docs, "|") + "|" + r.t.API))
	return "/sax-check-" + hex.EncodeToString(h[:5])
}

// honest404: an unknown path answers an error, never 2xx (main, docs and API hosts): 404 or 410,
// or another 4xx; 401, 403, 408, 429, 5xx, a main or docs host's redirect to sign-in, and anything
// else settle nothing. The API's unknown path is under
// its base path (an API may serve a site at its host's root), and it must answer in JSON: a JSON
// media type and a body that parses as JSON.
func (r *run) honest404() {
	res := Result{ID: checkcatalog.Honest404, Stage: "Connect", Hard: true}
	ef := Result{ID: checkcatalog.ErrorFormat, Stage: "Connect", Hard: true}
	var bases []string
	if r.main != nil {
		bases = append(bases, r.main.Scheme+"://"+r.main.Host)
	}
	for _, d := range r.openDocs() {
		if u, err := url.Parse(cmp.Or(d.FinalURL, d.URL)); err == nil {
			bases = append(bases, u.Scheme+"://"+u.Host)
		}
	}
	apiBase := ""
	if u, err := url.Parse(r.t.API); err == nil && u.Host != "" {
		apiBase = u.Scheme + "://" + u.Host + strings.TrimRight(u.EscapedPath(), "/")
		bases = append(bases, apiBase)
	}
	var soft, honest, unsettled []string
	for _, h := range uniq(bases...) {
		accept := ""
		if h == apiBase {
			accept = "application/json"
		}
		probed := h + r.nonsensePath()
		resp := r.c.Do(r.ctx, Request{URL: probed, Check: checkcatalog.Honest404, Accept: accept})
		res.Evidence = appendN(res.Evidence, resp.N)
		if !resp.OK() {
			if h == apiBase {
				ef.Status, ef.Summary = NotChecked, "the API's unknown path wasn't read: "+cmp.Or(resp.Refused, resp.Error)
				ef.Evidence = appendN(ef.Evidence, resp.N)
			}
			continue
		}
		settled := resp.Status >= 400 && resp.Status < 500 && resp.Status != 408 && resp.Status != 429
		switch {
		case resp.Status >= 200 && resp.Status < 300 && h != apiBase && toSignIn(probed, resp.FinalURL):
			// A SaaS root that takes unknown paths for an account's name sends them to sign-in:
			// whether the path exists can't be told from outside.
			unsettled = append(unsettled, fmt.Sprintf("%s answers %d%s: redirected to sign-in; can't tell", probed, resp.Status, redirectedTo(probed, resp.FinalURL)))
		case resp.Status >= 200 && resp.Status < 300:
			soft = append(soft, fmt.Sprintf("%s answers %d%s, for a path that doesn't exist", probed, resp.Status, redirectedTo(probed, resp.FinalURL)))
		case resp.Status == 401 || resp.Status == 403:
			// Sign-in, or a firewall, answered: it says nothing of whether the path exists.
			unsettled = append(unsettled, fmt.Sprintf("%s answered %d%s: sign-in or a firewall; can't tell", h, resp.Status, redirectedTo(probed, resp.FinalURL)))
		case settled:
			honest = append(honest, fmt.Sprintf("%s answers %d", h, resp.Status))
		case resp.Status == 408 || resp.Status == 429 || resp.Status >= 500:
			unsettled = append(unsettled, fmt.Sprintf("%s answered %d", h, resp.Status))
		}
		if h == apiBase {
			ef.Evidence = appendN(ef.Evidence, resp.N)
			ct := strings.ToLower(resp.Header["content-type"])
			media, _, _ := mime.ParseMediaType(ct)
			isJSON := media == "application/json" || strings.HasSuffix(media, "+json")
			switch {
			case resp.Status < 400:
				ef.Status, ef.Summary = NotChecked, fmt.Sprintf("the API answered an unknown path %d, not an error", resp.Status)
			case !settled:
				ef.Status, ef.Summary = NotSettled, fmt.Sprintf("the API answered an unknown path %d, which settles nothing", resp.Status)
			case isJSON && (resp.Truncated || json.Valid(resp.Body)):
				ef.Status, ef.Summary = Pass, fmt.Sprintf("the API answers an unknown path %d in JSON (%s)", resp.Status, ct)
			case isJSON:
				ef.Status, ef.Summary = Fail, fmt.Sprintf("the API answers an unknown path (%s) %d labeled %s, but the body isn't JSON", resp.FinalURL, resp.Status, ct)
			case looksHTML(resp.Body, ct):
				ef.Status, ef.Summary = Fail, fmt.Sprintf("the API answers an unknown path (%s) %d with an HTML page (%s), not JSON", resp.FinalURL, resp.Status, cmp.Or(ct, "no content type"))
			default:
				ef.Status, ef.Summary = Fail, fmt.Sprintf("the API answers an unknown path (%s) %d in %s, not JSON", resp.FinalURL, resp.Status, cmp.Or(ct, "no content type"))
			}
		}
	}
	switch {
	case len(soft) > 0:
		res.Status, res.Summary = Fail, strings.Join(soft, "; ")
	case len(honest) == 0 && len(unsettled) > 0:
		// A 408, 429 or 5xx settles nothing (docs/check/checks.md).
		res.Status, res.Summary = NotSettled, "no answer settled it: "+strings.Join(unsettled, "; ")
	case len(honest) == 0:
		res.Status, res.Summary = NotChecked, "no host answered"
	default:
		res.Status, res.Summary = Pass, "unknown paths get an error: "+strings.Join(honest, "; ")
		if len(unsettled) > 0 {
			res.Summary += " (not settled: " + strings.Join(unsettled, "; ") + ")"
		}
	}
	if ef.Status == "" {
		ef.Status, ef.Summary = NotChecked, "no API host answered"
		if apiBase == "" {
			ef.Summary = r.noInput(noAPIFound, "no API host configured")
		}
	}
	r.add(res)
	r.add(ef)
}

var (
	// signInSegments are the path segments of a sign-in page (a trailing .html, .php… aside).
	// (oauth and authorize aren't: a docs host's catch-all may land on its OAuth guide.)
	signInSegments = map[string]bool{"login": true, "log-in": true, "log_in": true, "signin": true, "sign-in": true,
		"sign_in": true, "auth": true, "sso": true}
	// signInHosts are the first labels of a sign-in host (login.vendor.com).
	signInHosts = map[string]bool{"login": true, "log-in": true, "signin": true, "sign-in": true, "auth": true,
		"sso": true, "accounts": true}
	pageSuffixRE = regexp.MustCompile(`(?i)\.(html?|php|aspx?|jsp)$`)
)

// ToSignIn is toSignIn, for sax-check's reading of agents' redirects.
func ToSignIn(probed, final string) bool { return toSignIn(probed, final) }

// toSignIn reports whether a request to probed was redirected to a sign-in page: final is another
// URL, and its path has a sign-in segment probed's didn't, or its host is another, sign-in, host,
// or another host asked to authorize a client (OAuth's client_id with redirect_uri or
// response_type in the query).
func toSignIn(probed, final string) bool {
	if final == "" || final == probed {
		return false
	}
	pu, err1 := url.Parse(probed)
	fu, err2 := url.Parse(final)
	if err1 != nil || err2 != nil {
		return false
	}
	if !strings.EqualFold(pu.Hostname(), fu.Hostname()) {
		if label, _, _ := strings.Cut(strings.ToLower(fu.Hostname()), "."); signInHosts[label] {
			return true
		}
		if q := fu.Query(); fu.Host != "" && q.Get("client_id") != "" && (q.Get("redirect_uri") != "" || q.Get("response_type") != "") {
			return true
		}
	}
	had := map[string]bool{}
	for _, seg := range strings.Split(strings.ToLower(pu.Path), "/") {
		had[pageSuffixRE.ReplaceAllString(seg, "")] = true
	}
	for _, seg := range strings.Split(strings.ToLower(fu.Path), "/") {
		seg = pageSuffixRE.ReplaceAllString(seg, "")
		if signInSegments[seg] && !had[seg] {
			return true
		}
	}
	return false
}

// redirectedTo is " → <final>" when a request to probed ended at another URL, "" when it didn't.
func redirectedTo(probed, final string) string {
	if final == "" || final == probed {
		return ""
	}
	return " → " + final
}

var authWordsRE = regexp.MustCompile(`(?i)(api[ _-]?key|token|auth|credential|unauthori[sz]ed|forbidden|bearer|header|sign ?in|log ?in)`)

// payWordsRE names a payment or how to make one, read only on a 402 (paymentPhraseRE removed
// first: the status's own words say nothing the status didn't).
var (
	payWordsRE      = regexp.MustCompile(`(?i)\b(pay|paid|paying|payments?|x402|l402|credits?|billing|balance|top[ -]?up|subscribe|subscriptions?|plans?|upgrade|purchase|wallet|funds|invoices?|quota)\b`)
	paymentPhraseRE = regexp.MustCompile(`(?i)payment required`)
	camelRE         = regexp.MustCompile(`([a-z])([A-Z])`)
	// x402AcceptsRE is an x402 answer's payment options: an "accepts" list with one in it. A
	// structural match, so a body cut short by a read cap still shows it.
	x402AcceptsRE = regexp.MustCompile(`"accepts"\s*:\s*\[\s*\{`)
)

// Refusal is an API's answer to a request without a key (or one it refused): a 401, 402 or 403.
type Refusal struct {
	Status                       int
	ContentType, WWWAuthenticate string
	// PaymentRequired is an x402 PAYMENT-REQUIRED header's value ("" without one).
	PaymentRequired string
	Body            []byte
}

// RefusalClear reports whether a refusal says what's missing: a 401 or 403 names a key, token,
// header or sign-in, a 403 also a scope or permission, never "Forbidden" alone; a 402 names a key, or a payment or how to make one (an x402 header or
// "accepts" list, or payment words beyond "Payment Required"). An HTML page is never clear,
// except a 402 with an x402 PAYMENT-REQUIRED header, which says how to pay whatever the body.
// The probe and sax-check judge with it.
func RefusalClear(a Refusal) bool {
	b := strings.TrimSpace(string(a.Body))
	pay := a.Status == 402
	if pay && strings.TrimSpace(a.PaymentRequired) != "" {
		return true
	}
	if looksHTML(a.Body, a.ContentType) {
		return false
	}
	named := b
	if a.Status == 403 {
		named = forbiddenRE.ReplaceAllString(b, "") // the status's own word
	}
	if authWordsRE.MatchString(named) || authWordsRE.MatchString(a.WWWAuthenticate) {
		return true
	}
	if a.Status == 403 {
		return namesGrant(b) || namesGrant(a.WWWAuthenticate)
	}
	if !pay {
		return false
	}
	return x402AcceptsRE.MatchString(b) || payWordsRE.MatchString(payWords(b)) || payWordsRE.MatchString(payWords(a.WWWAuthenticate))
}

// payWords is s with codes spelled as words ("INSUFFICIENT_BALANCE", "insufficientFunds",
// "credits-exhausted" read as theirs) and the status's own words ("Payment Required",
// "PAYMENT_REQUIRED") removed.
func payWords(s string) string {
	return paymentPhraseRE.ReplaceAllString(spellCodes(s), "")
}

// authError: the API's unauthenticated answer says what's missing (a Fact: agents' runs decide
// whether they met it). It returns the answer, the baseline default-client-ua compares against.
func (r *run) authError() *Response {
	res := Result{ID: checkcatalog.AuthErrorClarity, Stage: "Connect", Status: Fact}
	target := cmp.Or(r.t.APIProbe, r.t.API)
	if target == "" {
		res.Status, res.Summary = NotChecked, r.noInput(noAPIFound, "no API configured")
		r.add(res)
		return nil
	}
	resp := r.c.Do(r.ctx, Request{URL: target, Check: checkcatalog.AuthErrorClarity, Accept: "application/json"})
	res.Evidence = appendN(res.Evidence, resp.N)
	switch {
	case !resp.OK():
		res.Status, res.Summary = NotChecked, fmt.Sprintf("%s: %s", target, statusText(resp.Status, resp.Error+resp.Refused))
	case resp.Status != 401 && resp.Status != 402 && resp.Status != 403:
		res.Status, res.Summary = NotChecked, fmt.Sprintf("%s answered %d without a key, not 401, 402 or 403", target, resp.Status)
	default:
		res.Summary = describeAuthError(Refusal{Status: resp.Status, ContentType: resp.Header["content-type"],
			WWWAuthenticate: resp.Header["www-authenticate"], PaymentRequired: resp.Header["payment-required"], Body: resp.Body})
	}
	r.add(res)
	return resp
}

// describeAuthError says, plainly, what an unauthenticated answer tells an agent; whether it says
// what's missing is RefusalClear's.
func describeAuthError(a Refusal) string {
	b := strings.TrimSpace(string(a.Body))
	missing, opaque := "naming what's missing", "without naming a key, token or header"
	if a.Status == 402 {
		missing, opaque = "saying what's missing (a key or a payment)", "without saying what's missing (a key, a payment or how to pay)"
	}
	clear := RefusalClear(a)
	switch {
	case clear && a.Status == 402 && strings.TrimSpace(a.PaymentRequired) != "":
		return "without a key the API answers 402 with an x402 PAYMENT-REQUIRED header, which says how to pay"
	case looksHTML(a.Body, a.ContentType):
		return fmt.Sprintf("without a key the API answers %d with an HTML page, which names no header or key", a.Status)
	case b == "" && a.WWWAuthenticate == "":
		return fmt.Sprintf("without a key the API answers %d with an empty body and no WWW-Authenticate header", a.Status)
	case clear:
		return fmt.Sprintf("without a key the API answers %d %s: %s", a.Status, missing, excerpt([]byte(cmp.Or(b, "WWW-Authenticate: "+a.WWWAuthenticate)), 200))
	default:
		return fmt.Sprintf("without a key the API answers %d %s: %s", a.Status, opaque, excerpt([]byte(cmp.Or(b, "WWW-Authenticate: "+a.WWWAuthenticate)), 200))
	}
}

// ChallengeBody reports whether a body is a bot wall's challenge page, by its markers alone (no
// status or header needed): kind's body-marker branch, which the crawl's filter also reads.
func ChallengeBody(b []byte) bool {
	body := strings.ToLower(excerpt(b, 4000))
	return strings.Contains(body, "just a moment...") && strings.Contains(body, "challenge") ||
		strings.Contains(body, "vercel security checkpoint") || strings.Contains(body, "_incapsula_resource") ||
		strings.Contains(body, "captcha-delivery.com") || strings.Contains(body, "px-captcha")
}

// kind classifies an answer for the user-agent checks.
func kind(resp *Response) string {
	if !resp.OK() {
		return "error"
	}
	body := strings.ToLower(excerpt(resp.Body, 4000))
	blockStatus := resp.Status == 401 || resp.Status == 403 || resp.Status == 406 || resp.Status == 451 || resp.Status == 503
	h := resp.Header
	if strings.Contains(strings.ToLower(h["cf-mitigated"]), "challenge") || h["x-vercel-mitigated"] != "" ||
		h["x-amzn-waf-action"] != "" || (h["x-datadome"] != "" && blockStatus) ||
		ChallengeBody(resp.Body) ||
		blockStatus && strings.Contains(body, "access denied") && strings.Contains(body, "reference #") {
		return "challenge"
	}
	switch {
	case resp.Status == 429:
		return "rate"
	case resp.Status == 406 || resp.Status == 451 || resp.Status == 403 || resp.Status == 503:
		return "blocked"
	case resp.Status == 401:
		return "auth"
	case resp.Status >= 500:
		return "error"
	}
	return "ok"
}

// layer names the likely blocking layer from an answer's headers.
func layer(resp *Response) string {
	h := resp.Header
	switch {
	case h["cf-mitigated"] != "" || h["cf-ray"] != "" || strings.Contains(strings.ToLower(h["server"]), "cloudflare"):
		return "Cloudflare"
	case h["x-vercel-mitigated"] != "" || strings.Contains(strings.ToLower(h["server"]), "vercel"):
		return "Vercel"
	case h["x-amzn-waf-action"] != "" || strings.Contains(strings.ToLower(h["server"]), "cloudfront") || strings.Contains(strings.ToLower(h["via"]), "cloudfront"):
		return "AWS WAF or CloudFront"
	case strings.Contains(strings.ToLower(h["server"]), "akamai"):
		return "Akamai"
	}
	return "the origin server or a plugin"
}

// defaultClientUA: the API answers common HTTP clients' default user agents as it answers the
// probe's own.
func (r *run) defaultClientUA(base *Response) {
	res := Result{ID: checkcatalog.DefaultClientUA, Stage: "Connect", Hard: true}
	target := cmp.Or(r.t.APIProbe, r.t.API)
	if base != nil {
		res.Evidence = appendN(res.Evidence, base.N) // the answer compared against, or why there's none
	}
	if base == nil || !base.OK() {
		res.Status, res.Summary = NotChecked, "the API's unauthenticated answer wasn't read"
		if target == "" && r.t.FindInputs {
			res.Summary = noAPIFound // one reason with auth-error-clarity's and error_format's
		}
		r.add(res)
		return
	}
	bk := kind(base)
	var refused, rate, unanswered, same []string
	for _, cu := range clientUAs {
		resp := r.c.Do(r.ctx, Request{URL: target, Check: checkcatalog.DefaultClientUA, UserAgent: cu.ua, Accept: "application/json"})
		res.Evidence = appendN(res.Evidence, resp.N)
		if !resp.OK() {
			// No answer settles nothing: it's not "answered the same".
			unanswered = append(unanswered, fmt.Sprintf("%s (%s)", cu.name, cmp.Or(resp.Refused, resp.Error, "no answer")))
			continue
		}
		k := kind(resp)
		// A challenge where the probe got a plain refusal of the same status (a WAF's 403 page
		// against the origin's 403) is a refusal too: compare kinds, not statuses.
		if (k == "challenge" || k == "blocked") && k != bk {
			again := r.c.Do(r.ctx, Request{URL: target, Check: checkcatalog.DefaultClientUA, UserAgent: cu.ua, Accept: "application/json"})
			res.Evidence = appendN(res.Evidence, again.N)
			switch k2 := kind(again); {
			case k2 == k, (k2 == "challenge" || k2 == "blocked") && k2 != bk:
				// Refused twice, the same way or the other (a challenge, then a block).
				refused = append(refused, fmt.Sprintf("%s (%s) gets %d (%s, likely %s) where our probe's user agent gets %d", cu.name, cu.ua, resp.Status, k, layer(resp), base.Status))
				continue
			case k2 == "rate" || k2 == "error":
				// The retry neither confirms nor clears the refusal: not settled, never "the same".
				unanswered = append(unanswered, fmt.Sprintf("%s (%d, then %s)", cu.name, resp.Status, statusText(again.Status, cmp.Or(again.Refused, again.Error))))
				continue
			}
		}
		if k == "rate" {
			rate = append(rate, cu.name)
			continue
		}
		if k == "error" {
			// An answered 5xx settles nothing either: the API may fail for this client alone.
			unanswered = append(unanswered, fmt.Sprintf("%s (%d)", cu.name, resp.Status))
			continue
		}
		same = append(same, fmt.Sprintf("%s %d", cu.name, resp.Status))
	}
	switch {
	case len(refused) > 0:
		res.Status, res.Summary = Fail, fmt.Sprintf("%s refuses default HTTP clients' user agents: %s", target, strings.Join(refused, "; "))
	case len(rate) > 0 || len(unanswered) > 0:
		var why []string
		if len(rate) > 0 {
			why = append(why, "rate-limited the probe for "+strings.Join(rate, ", "))
		}
		if len(unanswered) > 0 {
			why = append(why, "gave no answer to "+strings.Join(unanswered, ", "))
		}
		res.Status, res.Summary = NotSettled, fmt.Sprintf("%s %s", target, strings.Join(why, "; "))
	default:
		res.Status, res.Summary = Pass, fmt.Sprintf("%s answers default clients as it answers the probe (%d): %s", target, base.Status, strings.Join(same, ", "))
	}
	r.add(res)
}
