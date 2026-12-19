package cli

import (
	"flag"
	"fmt"
	"io"

	"github.com/standardax/sax/internal/measure"
	"github.com/standardax/sax/internal/price"
	"github.com/standardax/sax/internal/refusal"
)

// A -prices table that adds a model or changes a built-in price runs only once the person running
// sax has confirmed those prices: the command prints a CUSTOM PRICE NOTICE naming each one, with a
// code, and runs only with -confirm-prices <code>. Spend caps count a model's spend at its price, so a
// made-up price is a cap that doesn't hold; the code binds the confirmation to exactly the prices
// shown (another price, another code). It binds and makes visible; it is no authentication: anyone
// with the file can compute it. -estimate-only prints the notice with the estimate. The table is
// read once and held in memory (price.Custom), so a file changed after the check changes nothing.

// pricesFlags registers -prices (into *file, its help usage) and -confirm-prices, each given at
// most once.
func pricesFlags(fs *flag.FlagSet, file *string, usage string) *string {
	onceString(fs, "prices", usage, file)
	confirm := new(string)
	onceString(fs, "confirm-prices", "the code of the CUSTOM PRICE NOTICE this command printed for -prices, given only once the person running sax has confirmed those prices", confirm)
	return confirm
}

// onceString registers a string flag that refuses a second value: the last of two wouldn't be the
// one a reader of the command line sees first.
func onceString(fs *flag.FlagSet, name, usage string, p *string) {
	set := false
	fs.Func(name, usage, func(v string) error {
		if set {
			return fmt.Errorf("-%s given twice", name)
		}
		set, *p = true, v
		return nil
	})
}

// usePrices sets *dst to -prices (file) read once and checked against -confirm-prices (confirm),
// nil for none: 0, or the exit code (2) when refused, with the reason and the notice on stderr.
func usePrices(dst **price.Custom, file, confirm string, estimateOnly bool, stderr io.Writer) int {
	c, code, ok := pinPrices(file, confirm, estimateOnly, stderr)
	if !ok {
		return code
	}
	*dst = c
	return 0
}

// pinPrices reads -prices (file) once and checks it against -confirm-prices (confirm): the
// command's prices (nil for none), or ok false when refused, with code its exit (2) and the reason
// and the notice on stderr.
func pinPrices(file, confirm string, estimateOnly bool, stderr io.Writer) (c *price.Custom, code int, ok bool) {
	if file == "" {
		if confirm != "" {
			fmt.Fprintln(stderr, "sax: -confirm-prices goes with -prices")
			return nil, 2, false
		}
		return nil, 0, true
	}
	read, err := price.ReadCustomFile(file)
	if err != nil {
		fmt.Fprintln(stderr, "sax: -prices:", err)
		return nil, 2, false
	}
	switch {
	case len(read.Lines) == 0:
		if confirm != "" {
			fmt.Fprintln(stderr, "sax: -confirm-prices: -prices changes none of sax's own prices, so there's nothing to confirm")
			return nil, 2, false
		}
		return &read, 0, true
	case confirm == read.Code:
		fmt.Fprint(stderr, customNotice(read, true))
		return &read, 0, true
	case estimateOnly && confirm == "":
		fmt.Fprint(stderr, customNotice(read, false))
		return &read, 0, true
	}
	var said string
	if confirm == "" {
		said = "sax: -prices gives prices sax doesn't have: this command needs -confirm-prices, given only once the person running sax has confirmed them\n"
	} else {
		said = fmt.Sprintf("sax: -confirm-prices %q isn't this table's: its prices differ from the notice it came from; this table's notice is below\n", confirm)
	}
	said += customNotice(read, false)
	fmt.Fprint(stderr, said)
	measure.WriteRefusal(refusal.Record{Kind: refusal.KindPrices, Code: "R-APPROVAL", Notice: said,
		RequiredFlags: []string{"-confirm-prices <code>"}, Codes: []string{read.Code}})
	return nil, 2, false
}

// customNotice is the notice for c: what the command would price at custom prices (running false),
// or what it is pricing so as it starts (running true).
func customNotice(c price.Custom, running bool) string {
	out := "sax: CUSTOM PRICE NOTICE: this command would price these models at prices given in -prices, not sax's own:\n"
	if running {
		out = "sax: CUSTOM PRICES " + c.Code + ": this command prices these models at prices given in -prices, not sax's own:\n"
	}
	for _, l := range c.Lines {
		out += "  " + l.Text + "\n"
	}
	if !running {
		out += "Spend caps count these models' spend at these prices: if they're wrong, a cap doesn't hold. It runs only with -confirm-prices " +
			c.Code + ", once the person running sax has confirmed these prices. Other prices need a new notice.\n"
	}
	return out
}

// CheckPrices is -prices' check (pinPrices) for a wrapper to run before it does any work of its own
// (sax-check suite builds the suite and states its live-key notice first): ok false, with the exit
// code, when the command would be refused for its prices, the reason and the notice on stderr.
func CheckPrices(file, confirm string, estimateOnly bool, stderr io.Writer) (code int, ok bool) {
	_, code, ok = pinPrices(file, confirm, estimateOnly, stderr)
	return code, ok
}
