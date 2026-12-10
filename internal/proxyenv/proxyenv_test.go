package proxyenv

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

// A config of any size up to MaxSize, multi-byte characters across a part's edge included,
// comes back whole, every part valid UTF-8 and within ChunkSize.
func TestRoundTrip(t *testing.T) {
	for _, n := range []int{1, ChunkSize - 1, ChunkSize, ChunkSize + 1, 3*ChunkSize + 7, MaxSize - 4} {
		// "é" is two bytes: after a one-byte prefix, every part's edge falls inside one.
		cfg := []byte("x" + strings.Repeat("é", n/2))
		env, err := Encode(cfg)
		if err != nil {
			t.Fatalf("%d: %v", n, err)
		}
		for k, v := range env {
			if len(v) > ChunkSize || !utf8.ValidString(v) {
				t.Fatalf("%d: %s is %d bytes, valid %v", n, k, len(v), utf8.ValidString(v))
			}
		}
		got, err := Decode(func(k string) string { return env[k] })
		if err != nil || !bytes.Equal(got, cfg) {
			t.Fatalf("%d: round trip: %v (%d of %d bytes)", n, err, len(got), len(cfg))
		}
	}
}

func TestRefusals(t *testing.T) {
	if _, err := Encode(make([]byte, MaxSize+1)); err == nil {
		t.Error("an oversized config was encoded")
	}
	if _, err := Encode([]byte{'"', 0xff, '"'}); err == nil {
		t.Error("invalid UTF-8 was encoded")
	}
	const secret = "REAL-made-up-0123456789"
	env, _ := Encode([]byte(`{"real":"` + secret + `"}`))
	delete(env, PartVar(0))
	for _, get := range []func(string) string{
		func(string) string { return "" },
		func(k string) string { return env[k] },
		func(k string) string {
			if k == CountVar {
				return "999999"
			}
			return secret
		},
	} {
		_, err := Decode(get)
		if err == nil {
			t.Fatal("decoded a broken environment")
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("the error quotes a value: %v", err)
		}
	}
}

// Take reads the config and leaves none of its variables in the process's environment.
func TestTakeUnsets(t *testing.T) {
	const secret = "REAL-made-up-take-0123456789"
	cfg := []byte(`{"real":"` + secret + strings.Repeat(" ", 2*ChunkSize) + `"}`)
	env, err := Encode(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
	got, err := Take()
	if err != nil || !bytes.Equal(got, cfg) {
		t.Fatalf("Take: %v", err)
	}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, partPrefix) || strings.Contains(kv, secret) {
			t.Fatalf("left in the environment: %.20s…", kv)
		}
	}
}

// A broken count still leaves no part behind.
func TestTakeUnsetsOnError(t *testing.T) {
	const secret = "REAL-made-up-broken-0123456789"
	t.Setenv(CountVar, "many")
	t.Setenv(PartVar(0), secret)
	t.Setenv(PartVar(99), secret)
	if _, err := Take(); err == nil {
		t.Fatal("took a broken config")
	}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, partPrefix) || strings.Contains(kv, secret) {
			t.Fatalf("left in the environment: %.20s…", kv)
		}
	}
}

// An empty config is refused when it's encoded, not only when the proxy decodes it.
func TestEncodeRefusesEmpty(t *testing.T) {
	if _, err := Encode(nil); err == nil {
		t.Error("an empty config was encoded")
	}
}
