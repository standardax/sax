package main

import (
	"os"
	"strings"
	"testing"

	"github.com/standardax/sax/internal/proxyenv"
)

const madeUp = "REAL-made-up-proxy-0123456789"

func setConfig(t *testing.T, cfg string) {
	t.Helper()
	env, err := proxyenv.Encode([]byte(cfg))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
}

// -config-env reads the config from the environment and leaves no part of it there.
func TestConfigFromEnv(t *testing.T) {
	setConfig(t, `{"out_dir":"/out","credentials":[{"name":"k","flow":"static","parts":{"key":{"placeholder":"ph_0123456789abcdef","real":"`+madeUp+`","placement":["header:Authorization"]}},"scope":[{"host":"api.example.com"}]}]}`)
	c, err := loadConfig("", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Credentials) != 1 || c.Credentials[0].Parts["key"].Real != madeUp {
		t.Fatalf("config %+v", c.Credentials)
	}
	for _, kv := range os.Environ() {
		if strings.Contains(kv, madeUp) || strings.HasPrefix(kv, proxyenv.CountVar) {
			t.Fatalf("left in the environment: %.24s…", kv)
		}
	}
}

// A broken config's error never quotes the real value.
func TestConfigFromEnvErrorsQuoteNothing(t *testing.T) {
	for _, cfg := range []string{
		`{"out_dir":"/out","credentials":[{"parts":{"k":{"real":"` + madeUp + `"}}]` + madeUp,
		`{"out_dir":"/out","credentials":[{"parts":{"k":{"real":["` + madeUp + `"]}}}]}`,
		`{"credentials":[{"parts":{"k":{"real":"` + madeUp + `"}}}]}`,
	} {
		setConfig(t, cfg)
		_, err := loadConfig("", true)
		if err == nil {
			t.Fatalf("loaded %.20s…", cfg)
		}
		if strings.Contains(err.Error(), madeUp) {
			t.Fatalf("the error quotes the real value: %v", err)
		}
	}
	// Nothing in the environment at all is an error too.
	if _, err := loadConfig("", true); err == nil {
		t.Fatal("loaded an empty environment")
	}
}
