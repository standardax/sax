//go:build !linux

package sandbox

import "errors"

// gvListener: the trace's socket is Linux's (SOCK_SEQPACKET, SO_PEERCRED); sax never claims the
// process trace elsewhere (gvProbeOnce).
type gvListener struct{ endpoint string }

func gvListen(string) (*gvListener, error) {
	return nil, errors.New("sandbox: sax traces gVisor's processes only on Linux")
}

func (*gvListener) register(string, *gvSession) error {
	return errors.New("sandbox: no process trace here")
}
func (*gvListener) unregister(string) {}
