package gcslease

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/standardax/sax/internal/lock"
)

// TestLiveLease takes, renews, releases and takes over a lease in a real bucket, then deletes
// its object by its exact name. It runs only when SAX_LIVE_GCS names a gs://bucket/prefix.
func TestLiveLease(t *testing.T) {
	spec := os.Getenv("SAX_LIVE_GCS")
	if spec == "" {
		t.Skip("set SAX_LIVE_GCS=gs://bucket/prefix to run against a real bucket")
	}
	lk, err := lock.Open(spec)
	if err != nil {
		t.Fatal(err)
	}
	l := lk.(*Lease)
	l.TTL, l.Poll = 6*time.Second, 300*time.Millisecond
	var b [4]byte
	_, _ = rand.Read(b[:])
	name := "sax-live-lease-" + hex.EncodeToString(b[:])
	obj := l.object(name)
	ctx := context.Background()
	t.Cleanup(func() {
		if err := l.Bucket.Delete(ctx, obj, nil); err == nil {
			t.Logf("deleted %s", obj)
		}
	})
	release, err := l.Acquire(ctx, []string{name})
	if err != nil {
		t.Fatal(err)
	}
	first, gen1, err := l.Bucket.Get(ctx, obj)
	if err != nil {
		t.Fatal(err)
	}
	other := &Lease{Bucket: l.Bucket, Prefix: l.Prefix, TTL: l.TTL, Poll: l.Poll}
	wctx, cancel := context.WithTimeout(ctx, 2*l.TTL)
	_, werr := other.Acquire(wctx, []string{name})
	cancel()
	if werr == nil {
		t.Fatal("a held, renewed lease was taken")
	}
	_, gen2, _ := l.Bucket.Get(ctx, obj)
	if gen2 == gen1 {
		t.Fatal("the lease wasn't renewed")
	}
	release()
	if _, _, err := l.Bucket.Get(ctx, obj); err == nil {
		t.Fatal("release didn't delete the lease")
	}
	// A crashed holder's expired lease is taken over.
	var lb leaseBody
	_ = json.Unmarshal(first, &lb)
	lb.Holder, lb.Expires = "crashed/1/x", time.Now().Add(-time.Second)
	crashed, _ := json.Marshal(lb)
	zero := int64(0)
	if _, err := l.Bucket.Put(ctx, obj, crashed, &zero); err != nil {
		t.Fatal(err)
	}
	release, err = other.Acquire(ctx, []string{name})
	if err != nil {
		t.Fatal(err)
	}
	release()
	t.Logf("took, renewed (generation %d → %d), released and took over %s", gen1, gen2, obj)
}
