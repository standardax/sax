//go:build !saxprebuilt

package prebuilt

import "testing"

// A sax command built without the release tag carries no helper.
func TestNothingByDefault(t *testing.T) {
	if Available() {
		t.Fatal("a build without the saxprebuilt tag carries helpers")
	}
	if _, ok, err := Extract(t.TempDir(), "arm64", "sax-proxy"); ok || err != nil {
		t.Fatalf("Extract without a bundle: ok %v, err %v", ok, err)
	}
}
