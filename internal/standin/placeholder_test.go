package standin

import (
	"strings"
	"testing"
)

// A credential's placeholder keeps the real value's type prefix (an agent refused a Stripe
// placeholder that read "da_tcjt_…" as not a test key), and only the prefix: the rest is random.
func TestPlaceholderKeepsTypePrefix(t *testing.T) {
	for _, c := range []struct{ real, prefix string }{
		{"sk_test_51Habcdefghijklmnopqrstuvwxyz0123", "sk_test_"},
		{"sk_live_51Habcdefghijklmnopqrstuvwxyz0123", "sk_live_"},
		{"pk_test_TYooMQauvdEDq54NiTphI7jx", "pk_test_"},
		{"fc-0123456789abcdef0123456789abcdef", "fc-"},
		{"npg_AbCdEfGh1234", "npg_"},
		{"re_123456789_AbCdEfGhIjKlMnOp", "re_"},
		{"re_AbCdEfGh_1234567890abcdefXYZW", "re_"},
		{"sk-proj-abcdefghijklmnopqrstuvwxyz012345", "sk-proj-"},
		{"phc_abcdefghijklmnopqrstuvwxyz0123456789ABCD", "phc_"},
		{"whsec_abcdefghijklmnopqrstuvwxyz0123", "whsec_"},
		// Up to three lowercase segments and 16 characters, with 16 letters and digits left.
		{"sk-ant-api03-abcdefghijklmnopqrstuvwxyz", "sk-ant-api03-"},
		{"sb_secret_N7UND0UgjKTVK-Uodkm0Hg_xSvEMPvz", "sb_secret_"},
		{"sb_publishable_ACJWlzQHlZjBrEguHvfOxg_3BJgxAaH", "sb_publishable_"},
		{"rk_live_51HabcdefghijklmnopqrstuvwxyzABCDEFGH", "rk_live_"},
		{"rk_test_51HabcdefghijklmnopqrstuvwxyzABCDEFGH", "rk_test_"},
		{"whsec_live_abcdefghijklmnopqrstuvwxyz", "whsec_live_"},
		{"later-real-value-0123456789", "later-"},                           // past 8 characters, 16 must be left
		{"sb_secret_abcdefghijklmno", "sb_"},                                // so a short one keeps less
		{"one_two_three_four_abcdefghijklmnopqrstuvwxyz", "one_two_three_"}, // three segments at most
		{"Bearer_Token_abcdefghijklmnopqrstuvwxyz", "Bearer_"},              // past 8, only lowercase
		{"ab_cdefabcdef_ghijklmnopqrstuvwxyz0123", "ab_"},                   // a hex run ends it
		{"a0123_abcdefghijklmnopqrstuvwxyz", ""},                            // digits-heavy: not a segment
		{"abcd_efgh_ijklmn_opqrstuvwxyz0123456789", "abcd_efgh_"},           // 16 characters at most
		// Short passwords that start with a word keep nothing.
		{"password_12345678", ""},
		{"letmein-hunter2", ""},
		// No prefix: nothing ends in a separator, or the first segment could be the secret.
		{"AbCdEfGhIjKlMnOpQrStUvWx", ""},
		{"0123456789abcdef0123456789abcdef", ""},
		{"550e8400-e29b-41d4-a716-446655440000", ""},
		{"deadbeef-0123-4567-89ab-cdef01234567", ""},
		{"abcdefghij_0123456789abcdef", ""}, // longer than 8 characters
		// A short key's "prefix" would be most of it: it stays short or goes.
		{"sk_test_abcdefg", "sk_"},
		{"re_abcdefg", ""},
		{"abcdefgh_12345678", ""},
	} {
		if got := KeyPrefix(c.real); got != c.prefix {
			t.Errorf("KeyPrefix(%q) = %q, want %q", c.real, got, c.prefix)
		}
		for i := 0; i < 20; i++ {
			ph := Like(c.real)
			rest, real := ph[len(c.prefix):], c.real[len(c.prefix):]
			switch {
			case !strings.HasPrefix(ph, c.prefix) || len(ph) != len(c.real):
				t.Fatalf("Like(%q) = %q: not the prefix and length", c.real, ph)
			case ph == c.real || !DiffersEnough(rest, real):
				t.Fatalf("Like(%q) = %q: too close to the real value", c.real, ph)
			}
		}
	}
}

// PlaceholderLike's example says what the key looks like, so its whole type prefix is kept,
// however long (a Supabase secret key's "sb_secret_" became "sb_xxxxxx_" when the prefix was capped
// at 8 characters, and supabase-js refused it): the rest is random, and the placeholder is never
// the real value or close to it, even when the example is the real value itself.
func TestPlaceholderLikeKeepsTheExamplesPrefix(t *testing.T) {
	for _, c := range []struct{ example, real, prefix string }{
		{"sb_secret_N7UND0UgjKTVK-Uodkm0Hg_xSvEMPvz", "sb_secret_Zq3XrT9pLmK2vB-Wd8sFh1Jn_yCeGtAu", "sb_secret_"},
		// The real value's own prefix would be shorter: the example wins.
		{"sb_secret_N7UND0UgjKTVK-Uodkm0Hg_xSvEMPvz", "sb_secret_abcdefghijklmno", "sb_secret_"},
		{"sb_publishable_ACJWlzQHlZjBrEguHvfOxg_3BJgxAaH", "sb_publishable_Zz9YyXxWwVvUuTtSs_RrQqPpOo", "sb_publishable_"},
		{"sk_test_51HabcdefghijklmnopqrstuvwxyzABCDEFGH", "sk_test_51HrealrealrealrealrealrealREALREAL", "sk_test_"},
		{"rk_live_51HabcdefghijklmnopqrstuvwxyzABCDEFGH", "rk_live_51HrealrealrealrealrealrealREALREAL", "rk_live_"},
		{"re_AbCdEfGh_1234567890abcdefXYZW", "re_ZyXwVuTs_0987654321fedcbaQRST", "re_"},
		{"fc-0123456789abcdef0123456789abcdef", "fc-fedcba9876543210fedcba9876543210", "fc-"},
		// Any number of segments, and any length.
		{"xai_org_team_sandbox_AbCdEfGhIjKlMnOp1234", "real-value-0123456789", "xai_org_team_sandbox_"},
		// The example is the real value: the placeholder still differs in the random part.
		{"sb_secret_N7UND0UgjKTVK-Uodkm0Hg_xSvEMPvz", "sb_secret_N7UND0UgjKTVK-Uodkm0Hg_xSvEMPvz", "sb_secret_"},
		// Not a prefix: a UUID, a hex key, an uppercase start.
		{"550e8400-e29b-41d4-a716-446655440000", "123e4567-e89b-12d3-a456-426614174000", ""},
		{"0123456789abcdef0123456789abcdef", "fedcba9876543210fedcba9876543210", ""},
		{"deadbeef_cafe_0123456789abcdef", "deadbeef_cafe_0123456789abcdef", ""},
		// Too little left to randomize: fewer segments kept.
		{"sb_secret_abcdefg", "sb_secret_abcdefg", "sb_"},
		{"sb_secret_abcdefgh", "sb_secret_abcdefgh", "sb_secret_"},
		{"one_two_abc", "one_two_abcdefgh", ""},
		// Mixed case keeps keyPrefix's.
		{"Bearer_abcdefghijklmnop", "Bearer_qrstuvwxyzabcdef", "Bearer_"},
	} {
		if got := ExamplePrefix(c.example); got != c.prefix {
			t.Errorf("ExamplePrefix(%q) = %q, want %q", c.example, got, c.prefix)
			continue
		}
		for i := 0; i < 50; i++ {
			ph := For(c.example, c.real)
			switch {
			case !strings.HasPrefix(ph, c.prefix) || len(ph) != len(c.example):
				t.Fatalf("For(%q) = %q: not the example's prefix and length", c.example, ph)
			case ph == c.real || ph == c.example:
				t.Fatalf("For(%q, %q) = %q: the real value or the example", c.example, c.real, ph)
			case !DiffersEnough(ph[len(c.prefix):], c.example[len(c.prefix):]):
				t.Fatalf("For(%q) = %q: too close to the example", c.example, ph)
			case strings.HasPrefix(c.real, c.prefix) && !DiffersEnough(ph[len(c.prefix):], c.real[len(c.prefix):]):
				t.Fatalf("For(%q, %q) = %q: too close to the real value", c.example, c.real, ph)
			}
		}
	}
	// Without an example the real value shapes it.
	if ph := For("", "sb_secret_N7UND0UgjKTVK-Uodkm0Hg_xSvEMPvz"); !strings.HasPrefix(ph, "sb_secret_") || len(ph) != 41 {
		t.Errorf("no example: %q", ph)
	}
	// Nothing to randomize: never the value itself.
	for _, v := range []string{"________", "--------__"} {
		if ph := For(v, v); ph == v || len(ph) != 32 {
			t.Errorf("For(%q) = %q", v, ph)
		}
		if ph := Like(v); ph == v {
			t.Errorf("Like(%q) = %q", v, ph)
		}
	}
}

// Uppercase hex stays uppercase hex.
func TestShapeUppercaseHex(t *testing.T) {
	ph := Shape("DEADBEEF0123ABCD", "")
	if strings.Trim(ph, "0123456789ABCDEF") != "" || len(ph) != 16 {
		t.Errorf("%q", ph)
	}
}

// An example that starts with an HTTP auth scheme's word and a space ("JWT eyJ…") keeps the word:
// it's the value's readable part, which an agent sends as is, not part of the secret. Prefix
// segments after it are kept too. A word that could be the secret's (hex, a digit first), two
// spaces, or too little left to randomize keep nothing. A real value's prefix never keeps a word.
func TestExamplePrefixKeepsASchemeWord(t *testing.T) {
	for ex, want := range map[string]string{
		"JWT eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJrZXkiOiIxMjM0In0.abcdefghijklmnop": "JWT ",
		"Api-Key abcdef123456":                 "Api-Key ",
		"OAuth2 abcdef123456":                  "OAuth2 ",
		"Bearer sk_test_12345678abc":           "Bearer sk_test_",
		"JWT 1234567":                          "",
		"A 12345678":                           "",
		"123 12345678":                         "",
		"JWT  12345678":                        "",
		"deadbeef 12345678":                    "",
		"Averyveryverylongschemeword 12345678": "",
	} {
		if got := ExamplePrefix(ex); got != want {
			t.Errorf("ExamplePrefix(%q) = %q, want %q", ex, got, want)
			continue
		}
		if want == "" {
			continue
		}
		for i := 0; i < 20; i++ {
			if ph := For(ex, ""); !strings.HasPrefix(ph, want) || ph == ex || len(ph) != len(ex) {
				t.Fatalf("For(%q) = %q: want %q kept and the rest random", ex, ph, want)
			}
		}
	}
	for _, real := range []string{"JWT eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.abcdefgh", "Bearer abcdefghijklmnop"} {
		if KeyPrefix(real) != "" || TokenPrefix(real) != "" || strings.HasPrefix(For("", real), real[:4]) {
			t.Errorf("a real value's prefix kept its word: %q", real)
		}
	}
}
