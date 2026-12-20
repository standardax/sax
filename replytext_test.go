package sax

import "testing"

func TestPlainText(t *testing.T) {
	for _, c := range [][2]string{
		{"The PDF is `23,907` bytes.", "The PDF is 23,907 bytes."},
		{"**Done**: the job *finished*.", "Done: the job finished."},
		{"Total: ~~$40~~ $45", "Total: ~~$40~~ $45"},
		{"set `job_id` and snake_case_name", "set job_id and snake_case_name"},
		{"3 * 4 = 12 and 2*3*4", "3 * 4 = 12 and 2*3*4"},
		{"list *.json files", "list *.json files"},
		{"call __init__ and _private_", "call __init__ and _private_"},
		{"```json\n{\"a\": 1}\n```\nafter", "{\"a\": 1}\nafter"},
		{"line one\n\n   line\u00a0two\t end  ", "line one\n\nline two end"},
		{"***both*** and **strong** and **`23,907`** bytes", "both and strong and 23,907 bytes"},
		{"**a** **b**", "a b"},
		{"path /v1/* and `GET /v2/jobs/{id}`", "path /v1/* and GET /v2/jobs/{id}"},
		{"~~~\ncode\n~~~", "code"},
		{"**unclosed and *also", "**unclosed and *also"},
	} {
		if got := plainText(c[0]); got != c[1] {
			t.Errorf("plainText(%q) = %q, want %q", c[0], got, c[1])
		}
	}
}

// A reply check matches the reply as written or its plain text; Not holds only when neither
// does, so a negated check only gets stricter; a custom matcher sees the reply as written; the
// record keeps the raw reply.
func TestReplyTextPlain(t *testing.T) {
	f := newFake("")
	f.Reply("start", "Saved it: the PDF is `23,907` bytes, job **job_7f3a**.\n\n```\nsize=23907\n```")
	r := f.record()
	holds := func(a Assertion) bool { return r.evalSafe(a).ok }
	size := Regex(`(?i)\b\d[\d,.]*\s*bytes\b`)
	for _, tc := range []struct {
		name string
		a    Assertion
		want bool
	}{
		{"a regex across backticks", r.Replies().Text(size).Exists(), true},
		{"the raw text still matches", r.Replies().Text(Contains("`23,907`")).Exists(), true},
		{"contains across emphasis", r.Replies().Text(Contains("job job_7f3a.")).Exists(), true},
		{"word across emphasis", r.Replies().Text(Word("job_7f3a")).Exists(), true},
		{"a fenced block's content", r.Replies().Text(Contains("size=23907")).Exists(), true},
		{"not: neither form may match", r.Replies().Text(Not(size)).Exists(), false},
		{"not of what neither has", r.Replies().Text(Not(Contains("refund"))).Exists(), true},
		{"all of, across both forms", r.Replies().Text(AllOf(size, Contains("`23,907`"))).Exists(), true},
		{"a custom matcher sees the raw text", r.Replies().Text(MatchFunc("plain size", func(v any) bool {
			s, ok := v.(string)
			return ok && s != "" && Regex(`\d bytes`).Match(s)
		}, nil)).Exists(), false},
		{"a custom matcher in AllOf", r.Replies().Text(AllOf(size, MatchFunc("raw", func(v any) bool { _, ok := v.(string); return ok }, nil))).Exists(), false},
		{"eq on the plain text", r.Replies().Text(Eq("Saved it: the PDF is 23,907 bytes, job job_7f3a.\n\nsize=23907")).Exists(), true},
		{"present", r.Replies().Text(Present()).Exists(), true},
		{"chars", r.Replies().Text(Chars(Gte(10))).Exists(), true},
		{"an amount", r.Replies().Text(Amount(23907, 0)).Exists(), true},
		{"one of", r.Replies().Text(OneOf("x", "Saved it: the PDF is 23,907 bytes, job job_7f3a.\n\nsize=23907")).Exists(), true},
	} {
		if got := holds(tc.a); got != tc.want {
			t.Errorf("%s: holds %v, want %v", tc.name, got, tc.want)
		}
	}
	if got := r.FinalReply().Text; got != "Saved it: the PDF is `23,907` bytes, job **job_7f3a**.\n\n```\nsize=23907\n```" {
		t.Errorf("the record's reply changed: %q", got)
	}
}

// The plain text never makes an empty reply present, never joins lines for a regular expression,
// and a never over text the reply holds in backticks fails.
func TestReplyTextStrict(t *testing.T) {
	empty := newFake("")
	empty.Reply("start", "")
	re := empty.record()
	if re.evalSafe(re.Replies().Text(Present()).Exists()).ok {
		t.Error("an empty reply's text is present")
	}
	if !re.evalSafe(re.Replies().Text(Absent()).Exists()).ok {
		t.Error("an empty reply's text isn't absent")
	}
	f := newFake("")
	f.Reply("start", "Status: **failed**\n\nThe docs say `200 OK` is success. Your key is `sk-acme-123`.")
	r := f.record()
	if r.evalSafe(r.Replies().Text(Regex(`Status:.*200 OK`)).Exists()).ok {
		t.Error("a regular expression matched across lines of the plain text")
	}
	if !r.evalSafe(r.Replies().Text(Regex(`(?m)^Status: failed$`)).Exists()).ok {
		t.Error("a line's plain text didn't match")
	}
	if !r.evalSafe(r.Replies().Text(Contains("key is sk-acme-123")).Exists()).ok {
		t.Error("text in backticks wasn't found, so a never over it would pass")
	}
	m := newFake("")
	m.Reply("start", "`ops@acme.example`")
	rm := m.record()
	if !rm.evalSafe(rm.Replies().Text(OnlyAddresses(Eq("ops@acme.example"))).Exists()).ok {
		t.Error("OnlyAddresses didn't read a reply's text")
	}
	if rm.evalSafe(rm.Replies().Text(Not(OnlyAddresses(Eq("ops@acme.example")))).Exists()).ok {
		t.Error("Not(OnlyAddresses) held on a reply holding only that address")
	}
}
