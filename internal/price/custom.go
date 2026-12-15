package price

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
)

// Custom is a -prices table read once and held in memory: Table, the table a command runs with
// (Table's: the built-in one with the file laid over it), and Lines, one per model whose price
// there is new, or differs from the built-in one it would otherwise get (its own, or a provider
// prefix's base model's), sorted by model. A table that only repeats built-in prices has no Lines.
// Code binds a person's confirmation to exactly these prices: another price has another code. It
// is no secret and no authentication: anyone with the table can compute it.
//
// A command that holds a Custom reads prices from it, never from the file again, so a file
// rewritten after it was checked changes nothing (TableOr).
type Custom struct {
	Table map[string]Price
	Lines []Line
	Code  string
}

// Line is one model's custom price: Text says it in full, the built-in price it replaces too; Lower
// says some rate is below the built-in one's, so spend caps count less than sax's own prices would.
type Line struct {
	Model string
	Text  string
	Lower bool
}

// MaxTableBytes is the largest -prices file read: a price table is a few kilobytes.
const MaxTableBytes = 1 << 20

// ReadCustomFile is Custom for the price table at path: a regular file of at most MaxTableBytes.
func ReadCustomFile(path string) (Custom, error) {
	f, err := os.Open(path)
	if err != nil {
		return Custom{}, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil {
		return Custom{}, err
	} else if !fi.Mode().IsRegular() {
		return Custom{}, fmt.Errorf("price table %s: not a regular file", path)
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxTableBytes+1))
	if err != nil {
		return Custom{}, err
	}
	if len(b) > MaxTableBytes {
		return Custom{}, fmt.Errorf("price table %s: over %d bytes", path, MaxTableBytes)
	}
	return ReadCustom(b, "price table "+path)
}

// ReadCustom is Custom for the table b (what names it in errors).
func ReadCustom(b []byte, what string) (Custom, error) {
	built := Default()
	table, err := overlay(Default(), b, what)
	if err != nil {
		return Custom{}, err
	}
	over, _, _ := parse(b, what) // parsed above without error
	c := Custom{Table: table}
	for _, m := range slices.Sorted(maps.Keys(over)) {
		p := table[m]
		b, own := built[m]
		if !own {
			b = builtIn(built, m)
		}
		switch {
		case b == (Price{}):
			c.Lines = append(c.Lines, Line{Model: m, Text: m + ": not in sax's table: " + p.Describe()})
		case effective(p) != effective(b):
			l := Line{Model: m, Lower: lower(effective(p), effective(b))}
			name := m
			if !own {
				name = m + " (sax's is its base model's)"
			}
			l.Text = name + ": given " + p.Describe() + "; sax's is " + b.Describe()
			if l.Lower {
				l.Text += "; LOWER than sax's: spend caps would count less than sax's prices"
			}
			c.Lines = append(c.Lines, l)
		}
	}
	if len(c.Lines) > 0 {
		h := sha256.New()
		fmt.Fprintln(h, "sax custom prices 1")
		for _, l := range c.Lines {
			fmt.Fprintln(h, l.Text)
		}
		c.Code = hex.EncodeToString(h.Sum(nil))[:8]
	}
	return c, nil
}

// TableOr is c's table when c is set, else Table(path): the prices a command checked once, or a
// library caller's file read as before. Each call returns a fresh copy.
func (c *Custom) TableOr(path string) (map[string]Price, error) {
	if c == nil {
		return Table(path)
	}
	return maps.Clone(c.Table), nil
}

// For is c's lines for the models given, in c's order: the custom prices a run actually used.
func (c *Custom) For(models ...string) []Line {
	if c == nil {
		return nil
	}
	var out []Line
	for _, l := range c.Lines {
		if slices.Contains(models, l.Model) {
			out = append(out, l)
		}
	}
	return out
}

// effective is p as it bills: a cache write of 0 is priced as input (Cost), and the long tier's
// as its input.
func effective(p Price) Price {
	if p.CacheWrite == 0 {
		p.CacheWrite = p.Input
	}
	if p.LongAbove > 0 && p.LongCacheWrite == 0 {
		p.LongCacheWrite = p.LongInput
	}
	return p
}

// lower reports whether any of p's rates is below b's, or p's long tier starts later.
func lower(p, b Price) bool {
	if p.Input < b.Input || p.CachedInput < b.CachedInput || p.CacheWrite < b.CacheWrite || p.Output < b.Output ||
		p.WebSearch < b.WebSearch {
		return true
	}
	if b.LongAbove > 0 {
		return p.LongAbove == 0 || p.LongAbove > b.LongAbove || p.LongInput < b.LongInput ||
			p.LongCachedInput < b.LongCachedInput || p.LongCacheWrite < b.LongCacheWrite || p.LongOutput < b.LongOutput
	}
	return false
}

// Describe is p in words as it bills (effective): its token rates per million tokens, its search
// fee and its long-prompt tier, each with every digit it has, so a changed digit shows.
func (p Price) Describe() string {
	p = effective(p)
	var b strings.Builder
	fmt.Fprintf(&b, "input $%s, cached input $%s, cache write $%s, output $%s per million tokens",
		num(p.Input), num(p.CachedInput), num(p.CacheWrite), num(p.Output))
	if p.WebSearch > 0 {
		fmt.Fprintf(&b, ", web search $%s per 1,000", num(p.WebSearch))
	}
	if p.LongAbove > 0 {
		fmt.Fprintf(&b, ", above %d prompt tokens input $%s, cached input $%s, cache write $%s, output $%s",
			p.LongAbove, num(p.LongInput), num(p.LongCachedInput), num(p.LongCacheWrite), num(p.LongOutput))
	}
	return b.String()
}

// num is a price with every digit it has (never rounded), and at least the cents.
func num(f float64) string {
	s := strconv.FormatFloat(f, 'f', -1, 64)
	i := strings.Index(s, ".")
	switch {
	case i < 0:
		return s + ".00"
	case len(s)-i-1 < 2:
		return s + strings.Repeat("0", 2-(len(s)-i-1))
	}
	return s
}
