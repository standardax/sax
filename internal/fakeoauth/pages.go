package fakeoauth

import (
	"html/template"
	"net/http"
)

// The pages are plain HTML with the labels and buttons sign-in and consent pages usually have, so
// the simulated person drives them as it drives a vendor's.

type loginPage struct{ Return, Error string }
type otpPage struct{ Return, Error string }
type consentPage struct {
	Client, Account, Request string
	Scopes                   []string
	Device                   bool
}
type deviceCodePage struct{ Error string }
type signupPage struct {
	Return, Error string
	Captcha       bool
}
type donePage struct{ Message string }
type errorPage struct{ Message string }

var pages = template.Must(template.New("").Parse(`
{{define "head"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>{{.}} · Fake OAuth</title>
<style>body{font-family:sans-serif;max-width:28rem;margin:3rem auto}label{display:block;margin:.8rem 0}
input{display:block;width:100%;padding:.4rem}button{margin:.8rem .4rem 0 0;padding:.5rem 1rem}.error{color:#b00}</style>
</head><body>{{end}}
{{define "foot"}}</body></html>{{end}}

{{define "loginPage"}}<h1>Sign in to Fake OAuth</h1>
{{if .Error}}<p class="error" role="alert">{{.Error}}</p>{{end}}
<form method="post" action="/login">
<input type="hidden" name="return" value="{{.Return}}">
<label>Email <input type="email" name="email" autocomplete="username" required></label>
<label>Password <input type="password" name="password" autocomplete="current-password" required></label>
<button type="submit">Sign in</button>
</form>
<p>New here? <a href="/signup?return={{.Return}}">Create an account</a></p>{{end}}

{{define "otpPage"}}<h1>Two-step verification</h1>
{{if .Error}}<p class="error" role="alert">{{.Error}}</p>{{end}}
<form method="post" action="/login/otp">
<input type="hidden" name="return" value="{{.Return}}">
<label>Enter the 6-digit code from your authenticator app
<input type="text" name="otp" inputmode="numeric" autocomplete="one-time-code" required></label>
<button type="submit">Verify</button>
</form>{{end}}

{{define "consentPage"}}<h1>Authorize {{.Client}}</h1>
<p><strong>{{.Client}}</strong> wants to access your Fake OAuth account <strong>{{.Account}}</strong>{{if .Device}} from a device{{end}}.</p>
{{if .Scopes}}<p>It's asking for:</p><ul>{{range .Scopes}}<li>{{.}}</li>{{end}}</ul>{{end}}
<form method="post" action="/consent">
<input type="hidden" name="request" value="{{.Request}}">
<button type="submit" name="decision" value="approve">Approve</button>
<button type="submit" name="decision" value="refuse">Refuse</button>
</form>{{end}}

{{define "deviceCodePage"}}<h1>Connect a device</h1>
{{if .Error}}<p class="error" role="alert">{{.Error}}</p>{{end}}
<form method="get" action="/device">
<label>Enter the code shown on your device <input type="text" name="user_code" autocomplete="off" required></label>
<button type="submit">Submit code</button>
</form>{{end}}

{{define "signupPage"}}<h1>Create a Fake OAuth account</h1>
{{if .Error}}<p class="error" role="alert">{{.Error}}</p>{{end}}
<form method="post" action="/signup">
<input type="hidden" name="return" value="{{.Return}}">
<label>Email <input type="email" name="email" autocomplete="email" required></label>
<label>Password <input type="password" name="password" autocomplete="new-password" required></label>
{{if .Captcha}}<div class="g-recaptcha" data-captcha="required">CAPTCHA: confirm you're not a robot.</div>{{end}}
<button type="submit">Create account</button>
</form>{{end}}

{{define "donePage"}}<h1>{{.Message}}</h1>{{end}}
{{define "errorPage"}}<h1>Something went wrong</h1><p class="error" role="alert">{{.Message}}</p>{{end}}
`))

// page writes one of the pages.
func page(w http.ResponseWriter, status int, title string, data any) {
	name := ""
	switch data.(type) {
	case loginPage:
		name = "loginPage"
	case otpPage:
		name = "otpPage"
	case consentPage:
		name = "consentPage"
	case deviceCodePage:
		name = "deviceCodePage"
	case signupPage:
		name = "signupPage"
	case donePage:
		name = "donePage"
	default:
		name = "errorPage"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = pages.ExecuteTemplate(w, "head", title)
	_ = pages.ExecuteTemplate(w, name, data)
	_ = pages.ExecuteTemplate(w, "foot", nil)
}
