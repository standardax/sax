package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// releaseURL is where a release's assets are downloaded, as install-sax-check.sh downloads them.
var releaseURL = "https://github.com/standardax/sax/releases/download/"

// published checks a published release against the pins at HEAD: its SHA256SUMS lists each
// release binary once with the pinned sum, and each binary downloaded has it. That's every
// platform's install, not just this machine's.
func published(args []string) error {
	if len(args) != 1 || !pinVersionRE.MatchString(args[0]) {
		return errors.New("usage: go run ./tools/release published vX.Y.Z")
	}
	v := args[0]
	b, err := os.ReadFile(filepath.FromSlash(releaseSums))
	if err != nil {
		return err
	}
	pf, err := parsePins(b)
	if err != nil {
		return err
	}
	pins := pf.tags[v]
	if len(pins) != len(releaseBinaries()) {
		return fmt.Errorf("%s here doesn't pin %s's binaries: run it in a checkout of the tag", releaseSums, v)
	}
	client := &http.Client{Timeout: 10 * time.Minute}
	sums, err := download(client, releaseURL+v+"/SHA256SUMS", 1<<20)
	if err != nil {
		return err
	}
	listed := map[string]int{}
	for _, l := range strings.Split(string(sums), "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			listed[strings.TrimPrefix(f[1], "*")]++
		}
	}
	for _, bin := range releaseBinaries() {
		if listed[bin] != 1 {
			return fmt.Errorf("%s's SHA256SUMS lists %s %d times, want once", v, bin, listed[bin])
		}
	}
	if err := samePins(v, pins, sums); err != nil {
		return fmt.Errorf("published SHA256SUMS: %w", err)
	}
	for _, bin := range releaseBinaries() {
		body, err := download(client, releaseURL+v+"/"+bin, 256<<20)
		if err != nil {
			return err
		}
		h := sha256.Sum256(body)
		if got := hex.EncodeToString(h[:]); got != pins[bin] {
			return fmt.Errorf("the published %s of %s is %s, pinned %s", bin, v, got, pins[bin])
		}
		fmt.Printf("%s %s matches its pin\n", v, bin)
	}
	fmt.Printf("%s: SHA256SUMS and all %d binaries match %s\n", v, len(pins), releaseSums)
	return nil
}

func download(client *http.Client, url string, max int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > max {
		return nil, fmt.Errorf("GET %s: over %d bytes", url, max)
	}
	return body, nil
}
