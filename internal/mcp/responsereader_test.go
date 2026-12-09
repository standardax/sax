package mcp

import "io"

// ResponseReader is ResponseReaderEvents without an endpoint callback.
func ResponseReader(rc io.ReadCloser, contentType string, limit int, on func([]Message)) io.ReadCloser {
	return ResponseReaderEvents(rc, contentType, limit, on, nil)
}
