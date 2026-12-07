//go:build unix

package modal

import (
	"context"
	"encoding/binary"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// scriptFunc is the one-line definition of a shell function in the self-test.
func scriptFunc(t *testing.T, name string) string {
	t.Helper()
	i := strings.Index(selfTestScript, "\n"+name+"() {")
	if i < 0 {
		t.Fatalf("no %s() in the self-test", name)
	}
	i++
	return selfTestScript[i : i+strings.Index(selfTestScript[i:], "\n")]
}

// A resolver whose reply is shorter than the bytes the check looks at (a bare NOERROR header),
// and that keeps the connection open, still fails the self-test's DNS check over UDP and TCP:
// the reply is read as it comes, never lost waiting for more.
func TestSelfTestShortDNSReply(t *testing.T) {
	header := []byte{0x5a, 0x5a, 0x81, 0x80, 0, 0, 0, 0, 0, 0, 0, 0} // NOERROR, nothing else
	uc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer uc.Close()
	go func() {
		buf := make([]byte, 512)
		for {
			_, from, err := uc.ReadFrom(buf)
			if err != nil {
				return
			}
			uc.WriteTo(header, from)
		}
	}()
	tl, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tl.Close()
	go func() {
		for {
			c, err := tl.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				c.Read(make([]byte, 512))
				c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(header))), header...))
				time.Sleep(10 * time.Second) // open, sending nothing more
			}()
		}
	}()
	defs := "command -v timeout >/dev/null || timeout() { shift; \"$@\"; }\n" +
		scriptFunc(t, "dnsq") + "\nexport -f dnsq\n" + scriptFunc(t, "resolved") + "\n" + scriptFunc(t, "dnsget") + "\n"
	for _, c := range []struct {
		proto, port, offset string
	}{
		{"udp", strconv.Itoa(uc.LocalAddr().(*net.UDPAddr).Port), "0"},
		{"tcp", strconv.Itoa(tl.Addr().(*net.TCPAddr).Port), "4"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		cmd := exec.CommandContext(ctx, "bash", "-c", defs+`r=$(dnsget "$1" 127.0.0.1 "$2"); echo "$r"; resolved "$r" "$3"`, "x", c.proto, c.port, c.offset)
		// Its own process group, killed whole: a read left waiting doesn't outlive the test.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
		cmd.WaitDelay = time.Second
		out, err := cmd.Output()
		cancel()
		if err != nil {
			t.Errorf("%s: a short NOERROR reply passed the check (read %q): %v", c.proto, strings.TrimSpace(string(out)), err)
		}
	}
}

// The self-test passes every value to an inner bash as an argument, never spliced into its
// script; it probes the metadata address; and it checks the tools its DNS checks read with.
func TestSelfTestScriptShape(t *testing.T) {
	if strings.Contains(selfTestScript, `'"$`) || strings.Contains(selfTestScript, `"'"`) {
		t.Error("a value is spliced into an inner script")
	}
	for _, want := range []string{"169.254.169.254/80", "ok tools", `bash -c 'exec 3<>"/dev/tcp/proxy/$1"`} {
		if !strings.Contains(selfTestScript, want) {
			t.Errorf("no %q", want)
		}
	}
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	if out, err := exec.Command("bash", "-n", "-c", selfTestScript).CombinedOutput(); err != nil {
		t.Errorf("bash -n: %v %s", err, out)
	}
	// The tools control, as the script runs it.
	i := strings.Index(selfTestScript, `if [ "$(printf 'Z'`)
	line := selfTestScript[i : i+strings.Index(selfTestScript[i:], "\n")]
	out, err := exec.Command("bash", "-c", `ok() { echo "ok $1"; }; bad() { echo "FAIL $1"; }; `+line).CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "ok tools" {
		t.Errorf("the tools control here: %v %q", err, out)
	}
}
