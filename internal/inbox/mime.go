package inbox

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"strings"
)

// MaxRaw is the largest message read whole; a larger one is refused.
const MaxRaw = 32 << 20

var wordDecoder = &mime.WordDecoder{CharsetReader: func(charset string, in io.Reader) (io.Reader, error) {
	b, err := io.ReadAll(in)
	if err != nil {
		return nil, err
	}
	text, ok := charsetText(charset, b)
	if !ok {
		return nil, fmt.Errorf("charset %s", charset)
	}
	return strings.NewReader(text), nil
}}

// charsetText decodes b from the charsets read here: UTF-8 and US-ASCII (as they are),
// ISO-8859-1, and windows-1252 (the common vendor mail charset). false for another.
func charsetText(charset string, b []byte) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(charset)) {
	case "utf-8", "utf8", "us-ascii", "ascii", "":
		return string(b), true
	case "iso-8859-1", "latin1", "iso_8859-1", "l1":
		r := make([]rune, len(b))
		for i, c := range b {
			r[i] = rune(c)
		}
		return string(r), true
	case "windows-1252", "cp1252", "x-cp1252":
		r := make([]rune, len(b))
		for i, c := range b {
			r[i] = rune(c)
			if c >= 0x80 && c < 0xa0 && cp1252[c-0x80] != 0 {
				r[i] = cp1252[c-0x80]
			}
		}
		return string(r), true
	}
	return "", false
}

// cp1252 is windows-1252's 0x80–0x9F; 0 where it defines nothing (kept as the Latin-1 control).
var cp1252 = [32]rune{
	0x20AC, 0, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021, 0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0, 0x017D, 0,
	0, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014, 0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0, 0x017E, 0x0178,
}

// ParseRaw reads an RFC 5322 message: its headers, sender and recipients, subject, the first
// text and HTML bodies, and its attachments by name, size and SHA-256 (never their content).
func ParseRaw(raw []byte) (Message, error) {
	if len(raw) > MaxRaw {
		return Message{}, fmt.Errorf("the message is %d bytes, more than %d", len(raw), MaxRaw)
	}
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return Message{}, err
	}
	out := Message{Header: map[string][]string{}}
	for k, vs := range m.Header {
		for _, v := range vs {
			if d, err := wordDecoder.DecodeHeader(v); err == nil {
				v = d
			}
			out.Header[k] = append(out.Header[k], v)
		}
	}
	out.Subject = first(out.Header["Subject"])
	if a, err := mail.ParseAddress(first(m.Header["From"])); err == nil {
		out.From = a.Address
	} else {
		out.From = strings.TrimSpace(first(out.Header["From"]))
	}
	out.To = addresses(m.Header, "To")
	out.Cc = addresses(m.Header, "Cc")
	if err := walk(&out, textproto(m.Header), m.Body, 0); err != nil {
		return out, err
	}
	return out, nil
}

func first(vs []string) string {
	if len(vs) == 0 {
		return ""
	}
	return vs[0]
}

func addresses(h mail.Header, key string) []string {
	var out []string
	for _, v := range h[key] {
		as, err := mail.ParseAddressList(v)
		if err != nil {
			for _, p := range strings.Split(v, ",") {
				if p = strings.TrimSpace(p); p != "" {
					out = append(out, p)
				}
			}
			continue
		}
		for _, a := range as {
			out = append(out, a.Address)
		}
	}
	return out
}

// part is the headers walk reads.
type part interface{ Get(string) string }

func textproto(h mail.Header) part { return h }

// walk reads a part's body into out, descending into multiparts.
func walk(out *Message, h part, body io.Reader, depth int) error {
	if depth > 20 {
		return fmt.Errorf("the message nests more than 20 parts deep")
	}
	ctype := h.Get("Content-Type")
	if ctype == "" {
		ctype = "text/plain"
	}
	mt, params, err := mime.ParseMediaType(ctype)
	if err != nil {
		mt, params = "application/octet-stream", map[string]string{}
	}
	// A multipart without a boundary can't be split: it's kept whole, as an attachment, rather
	// than failing the message.
	if strings.HasPrefix(mt, "multipart/") && params["boundary"] != "" {
		mr := multipart.NewReader(body, params["boundary"])
		for {
			p, err := mr.NextRawPart()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return fmt.Errorf("reading a part: %w", err)
			}
			if err := walk(out, p.Header, p, depth+1); err != nil {
				return err
			}
		}
	}
	data, err := decode(h.Get("Content-Transfer-Encoding"), body)
	if err != nil {
		return err
	}
	disp, dparams, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
	name := dparams["filename"]
	if name == "" {
		name = params["name"]
	}
	if d, err := wordDecoder.DecodeHeader(name); err == nil {
		name = d
	}
	isText := mt == "text/plain" || mt == "text/html"
	if disp == "attachment" || name != "" || !isText {
		sum := sha256.Sum256(data)
		out.Attachments = append(out.Attachments, Attachment{Name: name, ContentType: mt, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])})
		return nil
	}
	// A body in a charset not read here keeps its bytes.
	text, ok := charsetText(params["charset"], data)
	if !ok {
		text = string(data)
	}
	switch {
	case mt == "text/html" && out.HTML == "":
		out.HTML = text
	case mt == "text/plain" && out.Text == "":
		out.Text = text
	}
	return nil
}

func decode(cte string, r io.Reader) ([]byte, error) {
	lr := io.LimitReader(r, MaxRaw)
	switch strings.ToLower(strings.TrimSpace(cte)) {
	case "base64":
		b, err := io.ReadAll(lr)
		if err != nil {
			return nil, err
		}
		clean := strings.Map(func(r rune) rune {
			if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
				return -1
			}
			return r
		}, string(b))
		out, err := base64.StdEncoding.DecodeString(clean)
		if err != nil {
			// Unpadded or damaged: keep what decodes.
			out, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(clean, "="))
			if err != nil {
				return nil, fmt.Errorf("a base64 part doesn't decode: %w", err)
			}
		}
		return out, nil
	case "quoted-printable":
		return io.ReadAll(quotedprintable.NewReader(lr))
	}
	return io.ReadAll(lr)
}
