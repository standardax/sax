package price

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readCustom(t *testing.T, table string) Custom {
	t.Helper()
	c, err := ReadCustom([]byte(table), "t")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A -prices table's lines are the models it adds or prices differently from the built-in table,
// as they bill; a table repeating built-in prices (cache write 0 read as input) has none and no
// code; the code changes with any price, a long tier's or a sub-cent digit's included.
func TestReadCustom(t *testing.T) {
	same := readCustom(t, `{"gpt-6.2-sol": {"input": 2.00, "cached_input": 0.10, "cache_write": 0, "output": 10.00}}`)
	if built := Default()["gpt-6.2-sol"]; same.Table["gpt-6.2-sol"].Input != built.Input || same.Table["gpt-6.2-sol"].LongAbove != built.LongAbove {
		t.Fatalf("built-in gpt-6.2-sol is %+v: restate it here (web_search and long are inherited)", built)
	}
	if len(same.Lines) != 0 || same.Code != "" {
		t.Errorf("a restated built-in price: lines %+v, code %q", same.Lines, same.Code)
	}
	c := readCustom(t, `{"gpt-mini-x": {"input": 0.75, "cached_input": 0.075, "output": 4.5, "web_search": 10}}`)
	want := "gpt-mini-x: not in sax's table: input $0.75, cached input $0.075, cache write $0.75, output $4.50 per million tokens, web search $10.00 per 1,000"
	if len(c.Lines) != 1 || c.Lines[0].Text != want || c.Lines[0].Model != "gpt-mini-x" || c.Lines[0].Lower || len(c.Code) != 8 {
		t.Errorf("new model: %+v code %q", c.Lines, c.Code)
	}
	if _, ok := c.Table["claude-sonnet-5-5"]; !ok {
		t.Error("the custom table dropped the built-in prices")
	}
	codes := map[string]string{c.Code: "first"}
	for _, table := range []string{
		`{"gpt-mini-x": {"input": 0.75, "cached_input": 0.0751, "output": 4.5, "web_search": 10}}`,
		`{"gpt-mini-x": {"input": 0.75, "cached_input": 0.075, "output": 4.5, "web_search": 10, "long": {"above": 1000, "input": 1, "output": 9}}}`,
		`{"gpt-6.2-sol": {"input": 2.00, "cached_input": 0.10, "output": 10.00, "long": {"above": 272000, "input": 4.0, "cached_input": 0.2, "output": 14.0}}}`,
	} {
		cc := readCustom(t, table)
		if cc.Code == "" || codes[cc.Code] != "" {
			t.Errorf("%s: code %q not new", table, cc.Code)
		}
		codes[cc.Code] = table
	}
	low := readCustom(t, `{"gpt-6.2-sol": {"input": 0.01, "output": 0.01}}`)
	if len(low.Lines) != 1 || !low.Lines[0].Lower || !strings.HasPrefix(low.Lines[0].Text, "gpt-6.2-sol: given input $0.01,") ||
		!strings.Contains(low.Lines[0].Text, "; sax's is input $2.00,") || !strings.Contains(low.Lines[0].Text, "LOWER than sax's") {
		t.Errorf("a lowered built-in price: %+v", low.Lines)
	}
	longOnly := readCustom(t, `{"gpt-6.2-sol": {"input": 2.00, "cached_input": 0.10, "output": 10.00, "long": {"above": 272000, "input": 4.0, "cached_input": 0.2, "output": 1.0}}}`)
	if len(longOnly.Lines) != 1 || !longOnly.Lines[0].Lower {
		t.Errorf("a lowered long tier alone: %+v", longOnly.Lines)
	}
	raised := readCustom(t, `{"gpt-6.2-sol": {"input": 3.00, "cached_input": 0.10, "output": 10.00}}`)
	if len(raised.Lines) != 1 || raised.Lines[0].Lower {
		t.Errorf("a raised built-in price: %+v", raised.Lines)
	}
	// A provider-prefixed name prices a built-in model: it reads as overriding it, not as new,
	// and keeps its search fee and long tier.
	alias := readCustom(t, `{"anthropic/claude-sonnet-5-5": {"input": 0.5, "output": 1}}`)
	if len(alias.Lines) != 1 || !alias.Lines[0].Lower || !strings.HasPrefix(alias.Lines[0].Text, "anthropic/claude-sonnet-5-5 (sax's is its base model's): given") {
		t.Errorf("a prefixed built-in model: %+v", alias.Lines)
	}
	if got, base := alias.Table["anthropic/claude-sonnet-5-5"].WebSearch, Default()["claude-sonnet-5-5"].WebSearch; got != base {
		t.Errorf("a prefixed name's search fee %v, want its base model's %v", got, base)
	}
	if got := alias.For("anthropic/claude-sonnet-5-5", "x"); len(got) != 1 {
		t.Errorf("For: %+v", got)
	}
	if got := (*Custom)(nil).For("x"); got != nil {
		t.Errorf("nil For: %+v", got)
	}
	for _, bad := range []string{`{"m": {"input": 1}}`, `{"a\nb: not in sax's table": {"input": 1, "output": 1}}`,
		`{"a\u001b[2Kb": {"input": 1, "output": 1}}`, `{"a b": {"input": 1, "output": 1}}`, `{"": {"input": 1, "output": 1}}`} {
		if _, err := ReadCustom([]byte(bad), "t"); err == nil {
			t.Errorf("%s was read", bad)
		}
	}
}

// ReadCustomFile reads only a regular file of at most MaxTableBytes; TableOr gives a copy of the
// table read, never the file again, and Table(path) without one.
func TestReadCustomFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prices.json")
	if err := os.WriteFile(path, []byte(`{"gpt-mini-x": {"input": 1, "output": 2}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := ReadCustomFile(path)
	if err != nil || c.Code == "" {
		t.Fatalf("%+v %v", c, err)
	}
	if err := os.WriteFile(path, []byte(`{"gpt-mini-x": {"input": 0.001, "output": 0.001}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tab, err := c.TableOr(path)
	if err != nil || tab["gpt-mini-x"].Input != 1 {
		t.Errorf("TableOr read the file again: %+v %v", tab["gpt-mini-x"], err)
	}
	tab["gpt-mini-x"] = Price{}
	if c.Table["gpt-mini-x"].Input != 1 {
		t.Error("TableOr's table is c's own")
	}
	if tab, err := (*Custom)(nil).TableOr(path); err != nil || tab["gpt-mini-x"].Input != 0.001 {
		t.Errorf("nil TableOr: %+v %v", tab["gpt-mini-x"], err)
	}
	if _, err := ReadCustomFile(dir); err == nil {
		t.Error("a folder was read")
	}
	big := filepath.Join(dir, "big.json")
	if err := os.WriteFile(big, []byte(`{"m": {"input": 1, "output": 1}}`+strings.Repeat(" ", MaxTableBytes)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadCustomFile(big); err == nil {
		t.Error("a table over MaxTableBytes was read")
	}
}
