//go:build !unix

package main

import "errors"

// readConfig needs file ownership, which only Unix has: the server runs in a Linux image.
func readConfig(string) ([]byte, error) { return nil, errors.New("fake-oauth runs on Unix only") }
