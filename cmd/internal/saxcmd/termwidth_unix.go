//go:build unix

package saxcmd

import (
	"os"
	"syscall"
	"unsafe"
)

// termWidth is the terminal f's width in columns (TIOCGWINSZ), or 0 when it doesn't say.
func termWidth(f *os.File) int {
	var ws struct{ Row, Col, X, Y uint16 }
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&ws))); errno != 0 {
		return 0
	}
	return int(ws.Col)
}
