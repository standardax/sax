package modal

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	modal "github.com/modal-labs/modal-client/go"
)

// ImageRef is where Modal pulls image from: sax's own images (sax/<name>:<tag>) from registry, as
// <registry>/sax-<name>:<tag>; any other as named. A sax image may carry the registry's digest
// (sax/<name>:<tag>@sha256:<64 hex>, as sax.lock may pin it): Modal then pulls exactly that
// image, whatever the tag points at now.
func ImageRef(image, registry string) (string, error) {
	rest, ok := strings.CutPrefix(image, "sax/")
	if !ok {
		if image == "" || strings.HasPrefix(image, "-") {
			return "", fmt.Errorf("modal: no image")
		}
		return image, nil
	}
	rest, digest, pinned := strings.Cut(rest, "@")
	if pinned && !digestRE.MatchString(digest) {
		return "", fmt.Errorf("modal: %s: want sax/<name>:<tag>@sha256:<64 hex digits>, the registry's digest", image)
	}
	if rest == "" || strings.ContainsAny(rest, "/ @") || !strings.Contains(rest, ":") {
		return "", fmt.Errorf("modal: %s: want sax/<name>:<tag>", image)
	}
	ref := registry + "/sax-" + rest
	if pinned {
		ref += "@" + digest
	}
	return ref, nil
}

// digestRE is an image digest as a registry gives it.
var digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// images caches built Modal images by app and reference (imageKey), for the process: one build
// per key at a time, builds of different keys side by side, a failed one tried again next time.
var images struct {
	mu   sync.Mutex
	byID map[string]*imageBuild
}

type imageBuild struct {
	done chan struct{}
	img  *modal.Image
	err  error
}

// buildImage is the Modal image for image (ImageRef), built (pulled) once per process.
func buildImage(ctx context.Context, mc *modal.Client, app *modal.App, image, registry string) (*modal.Image, error) {
	ref, err := ImageRef(image, registry)
	if err != nil {
		return nil, err
	}
	key := imageKey(app, ref)
	for {
		img, leaderGone, err := buildOnce(ctx, mc, app, ref, key)
		// The build this call waited on ended with its own caller's context, not this one's: the
		// entry is gone, so the next try builds (or waits for another caller's build).
		if leaderGone && ctx.Err() == nil {
			continue
		}
		return img, err
	}
}

// buildOnce builds ref under key, or waits for the build in progress; leaderGone reports that
// the build it waited on failed for its caller's context.
func buildOnce(ctx context.Context, mc *modal.Client, app *modal.App, ref, key string) (_ *modal.Image, leaderGone bool, _ error) {
	images.mu.Lock()
	if images.byID == nil {
		images.byID = map[string]*imageBuild{}
	}
	b := images.byID[key]
	if b == nil {
		b = &imageBuild{done: make(chan struct{})}
		images.byID[key] = b
		images.mu.Unlock()
		b.img, b.err = mc.Images.FromRegistry(ref, nil).Build(ctx, app, nil)
		if b.err != nil {
			b.err = fmt.Errorf("modal: the image %s: %w", ref, b.err)
			images.mu.Lock()
			delete(images.byID, key)
			images.mu.Unlock()
		}
		close(b.done)
		return b.img, false, b.err
	}
	images.mu.Unlock()
	select {
	case <-b.done:
		return b.img, errors.Is(b.err, context.Canceled) || errors.Is(b.err, context.DeadlineExceeded), b.err
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
}

// cacheImage puts a built image in the cache under app and ref (for tests' stand-ins).
func cacheImage(app *modal.App, ref string, img *modal.Image) {
	b := &imageBuild{done: make(chan struct{}), img: img}
	close(b.done)
	images.mu.Lock()
	defer images.mu.Unlock()
	if images.byID == nil {
		images.byID = map[string]*imageBuild{}
	}
	images.byID[imageKey(app, ref)] = b
}

// imageKey is an image's key in the cache: built for one app, it isn't reused for another.
func imageKey(app *modal.App, ref string) string { return app.AppID + "|" + ref }
