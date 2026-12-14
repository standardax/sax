package runner

import (
	"strings"
	"testing"

	"github.com/standardax/sax/internal/pattern"
	"github.com/standardax/sax/internal/rec"
	"github.com/standardax/sax/internal/standin"
)

// supaExample is a made-up Supabase secret key, PlaceholderLike's example.
const supaExample = "sb_secret_N7UND0UgjKTVK-Uodkm0Hg_xSvEMPvz"

var xScope = []pattern.Spec{{Host: "api.x.test", Path: "/*"}}

// The run's placeholders, a credential's and one made from PlaceholderLike's example, keep the
// prefix; fresh placeholders (offline Exec, FreshPlaceholders) keep it too.
func TestRunPlaceholdersKeepPrefix(t *testing.T) {
	t.Setenv("STRIPE_REAL", "sk_test_51Hrealrealrealrealrealreal01")
	t.Setenv("FIRE_REAL", "0123456789abcdef0123456789abcdef")
	t.Setenv("SUPA_REAL", "sb_secret_realrealrealrealREALREALre")
	spec := testSpec(t, "x/prefix")
	spec.Credentials = []CredentialSpec{
		{Name: "stripe", Flow: FlowStatic, Secrets: map[string]string{"key": "STRIPE_REAL"}, AgentEnv: map[string]string{"key": "STRIPE_KEY"}, Scope: xScope, Placement: map[string][]string{"key": {"header:Authorization"}}},
		{Name: "fire", Flow: FlowStatic, Secrets: map[string]string{"key": "FIRE_REAL"}, AgentEnv: map[string]string{"key": "FIRE_KEY"}, Scope: xScope,
			PlaceholderLike: map[string]string{"key": "fc-00000000000000000000000000000000"}, Placement: map[string][]string{"key": {"header:Authorization"}}},
		{Name: "supa", Flow: FlowStatic, Secrets: map[string]string{"key": "SUPA_REAL"}, AgentEnv: map[string]string{"key": "SUPABASE_SECRET_KEY"}, Scope: xScope,
			PlaceholderLike: map[string]string{"key": supaExample}, Placement: map[string][]string{"key": {"header:Authorization"}}},
	}
	r := runFake(t, spec, Hooks{Drive: startOnly}, &fakeSess{})
	if ph := r.Record.Placeholders["stripe/key"]; !strings.HasPrefix(ph, "sk_test_") || strings.Contains(ph, "realreal") {
		t.Errorf("stripe placeholder %q", ph)
	}
	if ph := r.Record.Placeholders["fire/key"]; !strings.HasPrefix(ph, "fc-") || len(ph) != len("fc-")+32 {
		t.Errorf("PlaceholderLike placeholder %q", ph)
	}
	if fresh := standin.Like(r.Record.Placeholders["stripe/key"]); !strings.HasPrefix(fresh, "sk_test_") || fresh == r.Record.Placeholders["stripe/key"] {
		t.Errorf("fresh placeholder %q", fresh)
	}
	supa := r.Record.Placeholders["supa/key"]
	if !strings.HasPrefix(supa, "sb_secret_") || len(supa) != len(supaExample) || strings.Contains(supa, "real") {
		t.Errorf("Supabase placeholder %q", supa)
	}
	// A fresh placeholder (offline Exec) is shaped by the same example.
	vars, err := agentVars(spec.Credentials[2], nil, map[string]string{"key": supa}, true)
	if err != nil {
		t.Fatal(err)
	}
	if fresh := vars["SUPABASE_SECRET_KEY"]; !strings.HasPrefix(fresh, "sb_secret_") || len(fresh) != len(supaExample) || fresh == supa {
		t.Errorf("fresh Supabase placeholder %q (recorded %q)", fresh, supa)
	}
}

// The harness key's placeholder keeps at most a short prefix of the real key (a non-standard
// sk-ant- key with a long third segment keeps only "sk-ant-") and is never the key; a standard
// key keeps its usual prefix.
func TestHarnessPlaceholderBounds(t *testing.T) {
	for key, wantPrefix := range map[string]string{
		"sk-ant-api03-" + strings.Repeat("k", 40):                           "sk-ant-api03-",
		"sk-ant-" + strings.Repeat("x", 30) + "-" + strings.Repeat("y", 20): "sk-ant-",
		"sk-ant-a-b-": standin.KeyPrefix("sk-ant-a-b-"), // a prefix that would leave under 8 random characters: keyPrefix's
	} {
		t.Setenv("SAX_TEST_KEY", key)
		r := &run{spec: Spec{Harness: "claude-code", KeyEnv: "SAX_TEST_KEY"}, h: lookupHarness("claude-code"), rec: &rec.Record{}}
		r.store.creds = map[string]*credRun{}
		if err := r.loadCredentials(); err != nil {
			if len(key) < 12 {
				continue // too short to redact
			}
			t.Fatal(err)
		}
		ph := r.store.harness.ph["api_key"]
		if ph == key || !strings.HasPrefix(ph, wantPrefix) || strings.HasPrefix(ph, key[:min(len(key), len(wantPrefix)+5)]) && len(key) > len(wantPrefix)+5 {
			t.Errorf("%.20s…: placeholder %.30s…", key, ph)
		}
	}
}

// A declared type prefix (PlaceholderPrefix) is kept whatever its case or
// separator ("EZTK" before the key's random part), when the real value starts with it: the rest
// is shaped like the real value (its length) or the example, and random. A real value that
// doesn't start with PlaceholderPrefix gets no such prefix: the placeholder never claims a type
// the key isn't. Fresh placeholders (offline Exec) and a keyless run's unset part keep it too.
func TestPlaceholderKeepsDeclaredPrefix(t *testing.T) {
	real := "EZTK" + strings.Repeat("a1B2c3D4", 5) // 44 characters
	t.Setenv("EZ_REAL", real)
	t.Setenv("REQ_REAL", real)
	t.Setenv("LIVE_REAL", "EZAK"+strings.Repeat("a1B2c3D4", 5))
	spec := testSpec(t, "x/declared")
	header := map[string][]string{"key": {"header:Authorization"}}
	spec.Credentials = []CredentialSpec{
		{Name: "ez", Flow: FlowStatic, Secrets: map[string]string{"key": "EZ_REAL"}, AgentEnv: map[string]string{"key": "EZ_KEY"}, Scope: xScope,
			PlaceholderPrefix: map[string]string{"key": "EZTK"}, Placement: header},
		{Name: "req", Flow: FlowStatic, Secrets: map[string]string{"key": "REQ_REAL"}, AgentEnv: map[string]string{"key": "REQ_KEY"}, Scope: xScope,
			RequirePrefix: map[string]string{"key": "EZTK"}, Placement: header},
		{Name: "like", Flow: FlowStatic, Secrets: map[string]string{"key": "EZ_REAL"}, AgentEnv: map[string]string{"key": "LIKE_KEY"}, Scope: xScope,
			PlaceholderPrefix: map[string]string{"key": "EZTK"}, PlaceholderLike: map[string]string{"key": "EZTK0123456789abcdef0123456789abcdef"}, Placement: header},
		{Name: "live", Flow: FlowStatic, Secrets: map[string]string{"key": "LIVE_REAL"}, AgentEnv: map[string]string{"key": "LIVE_KEY"}, Scope: xScope,
			PlaceholderPrefix: map[string]string{"key": "EZTK"}, Placement: header},
	}
	r := runFake(t, spec, Hooks{Drive: startOnly}, &fakeSess{})
	for _, c := range []struct {
		cred string
		n    int
	}{{"ez", len(real)}, {"like", 36}} {
		ph := r.Record.Placeholders[c.cred+"/key"]
		if !strings.HasPrefix(ph, "EZTK") || len(ph) != c.n || ph == real || !standin.DiffersEnough(ph[4:], real[4:]) {
			t.Errorf("%s: placeholder %q, want EZTK and %d characters, far from the real value", c.cred, ph, c.n)
		}
	}
	if ph := r.Record.Placeholders["live/key"]; strings.HasPrefix(ph, "EZTK") || strings.HasPrefix(ph, "EZAK") {
		t.Errorf("a real value without the declared prefix: placeholder %q", ph)
	}
	// Said in the verdict's notes, naming the variable, never the value or the prefix.
	notes := strings.Join(r.Verdict.Notes, "\n")
	if !strings.Contains(notes, "credential live: part key's placeholder doesn't keep its PlaceholderPrefix: LIVE_REAL doesn't start with it") ||
		strings.Contains(notes, "credential ez:") || strings.Contains(notes, "EZ") {
		t.Errorf("notes %q", notes)
	}
	// RequirePrefix isn't shown as written: it may be much of a key (a short type prefix is kept as before).
	if ph := r.Record.Placeholders["req/key"]; strings.HasPrefix(ph, "EZTK") {
		t.Errorf("RequirePrefix shown: placeholder %q", ph)
	}
	vars, err := agentVars(spec.Credentials[0], nil, map[string]string{"key": r.Record.Placeholders["ez/key"]}, true)
	if err != nil {
		t.Fatal(err)
	}
	if fresh := vars["EZ_KEY"]; !strings.HasPrefix(fresh, "EZTK") || len(fresh) != len(real) || fresh == r.Record.Placeholders["ez/key"] {
		t.Errorf("fresh placeholder %q", fresh)
	}
	if ph := unsetPlaceholder(spec.Credentials[0], "key"); !strings.HasPrefix(ph, "EZTK") || len(ph) < 20 {
		t.Errorf("keyless, unset: %q", ph)
	}
}

// A structured declared prefix longer than 16 characters, such as a deployment-scoped key's
// "dev:<deployment>|" (the deployment's name is the API host's, not a secret), is kept as written
// when the key is long enough that at least 16 letters and digits past it stay random and the
// prefix is under half the key: agents that compare the key's prefix with the host keep going.
// Past it the placeholder is random and far from the real value. A key too short for it, one
// with too little left to randomize, or one that doesn't start with it gets no declared prefix.
func TestPlaceholderKeepsLongStructuredPrefix(t *testing.T) {
	const pfx = "dev:quiet-falcon-650|"
	secret := strings.Repeat("eyJ2MiI6Ij", 5) + "Zk9xR2Q0" // 58 characters, letters and digits
	real := pfx + secret
	cr := CredentialSpec{Name: "dep", Flow: FlowStatic, PlaceholderPrefix: map[string]string{"key": pfx}}
	if got := declaredPrefix(cr, "key", real); got != pfx {
		t.Fatalf("declaredPrefix = %q, want %q", got, pfx)
	}
	for i := 0; i < 50; i++ {
		ph := placeholderFor(cr, "key", real)
		if !strings.HasPrefix(ph, pfx) || len(ph) != len(real) || ph == real || strings.Contains(ph, secret) ||
			!standin.DiffersEnough(ph[len(pfx):], secret) {
			t.Fatalf("placeholder %q: want %q kept, the rest random and far from the real value", ph, pfx)
		}
	}
	if ph := unsetPlaceholder(cr, "key"); !strings.HasPrefix(ph, pfx) || standin.Alnum(ph[len(pfx):]) < 16 {
		t.Errorf("keyless, unset: %q", ph)
	}
	for name, v := range map[string]string{
		"under twice the prefix":    pfx + strings.Repeat("a1", 10),                    // 41 characters: the prefix is over half
		"too little left to random": pfx + "a1b2c3d4e5f6g7h" + strings.Repeat("-", 40), // 15 letters and digits
		"another deployment":        "dev:other-whale-123|" + secret,
	} {
		if got := declaredPrefix(cr, "key", v); got != "" {
			t.Errorf("%s: declaredPrefix = %q, want none", name, got)
		}
		if ph := placeholderFor(cr, "key", v); strings.HasPrefix(ph, pfx) {
			t.Errorf("%s: placeholder %q keeps the prefix", name, ph)
		}
	}
}
