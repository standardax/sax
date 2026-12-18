package appfile

import "testing"

func TestCheck(t *testing.T) {
	for p, ok := range map[string]bool{
		"data/users.json": true, "db.yaml": true, "config/app.toml": true,
		"../x.json": false, "a/../../x": false, "/etc/passwd": false, "data/*.json": false, ".env": false, ".env.local": false,
		"config.env": false, "server.pem": false, "api.key": false, "id_rsa": false, ".npmrc": false, "credentials.json": false,
		"secrets.yaml": false, ".git/config": false, "": false,
	} {
		if got := Check(p) == ""; got != ok {
			t.Errorf("Check(%q) = %q", p, Check(p))
		}
	}
}
