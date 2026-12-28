//go:build linux

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"dl_conn/internal/config"
)

// The test binary runs itself as `dl_conn admin tui` on a pseudo terminal, with
// no daemon and a relay that refuses connections.
func init() {
	if dir := os.Getenv("DL_CONN_TUI_DIR"); dir != "" {
		// Under root the screen runs itself again as the npubs helper.
		if len(os.Args) > 1 && os.Args[1] == "npubs-helper" {
			signalDaemon = func(int) (int, error) { return 0, errors.New("no daemon in tests") }
			rootCmd.SetArgs(os.Args[1:])
			if err := rootCmd.Execute(); err != nil {
				os.Exit(1)
			}
			os.Exit(0)
		}
		signalDaemon = func(int) (int, error) { return 0, errors.New("no daemon in tests") }
		configPath = filepath.Join(dir, "config.yaml")
		daemonURL = func(*config.Config, int) string { return "http://127.0.0.1:1" }
		testRelays = []string{"ws://127.0.0.1:1"}
		if err := adminTUI(context.Background()); err != nil {
			fmt.Println("erro:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

type ptyOutput struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *ptyOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.Write(p)
}

func (o *ptyOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}

func TestAdminTUIFirstUse(t *testing.T) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip("no pseudo terminal here:", err)
	}
	defer func() { _ = master.Close() }()
	var n, unlock uint32
	for _, c := range []struct {
		request uintptr
		arg     unsafe.Pointer
	}{{syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)}, {syscall.TIOCGPTN, unsafe.Pointer(&n)},
		{syscall.TIOCSWINSZ, unsafe.Pointer(&struct{ rows, cols, x, y uint16 }{40, 100, 0, 0})}} {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), c.request, uintptr(c.arg)); e != 0 {
			t.Skip("no pseudo terminal here:", e)
		}
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip("no pseudo terminal here:", err)
	}
	dir := t.TempDir()
	// Run as root (in a user namespace, say), the screen leaves root for the
	// owner of the directory and edits the npubs through the helper.
	owner := os.Geteuid()
	if owner == 0 {
		owner = 1000
		if err := os.Chown(dir, owner, owner); err != nil {
			t.Skip("cannot give the directory away:", err)
		}
	}
	npub, _ := testNpub(t)
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "DL_CONN_TUI_DIR="+dir, "STATE_DIRECTORY=", "TERM=xterm", "NO_COLOR=1")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		t.Skip("cannot start on a pseudo terminal:", err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	_ = slave.Close()
	out := &ptyOutput{}
	read := make(chan struct{})
	go func() { _, _ = io.Copy(out, master); close(read) }()

	// step types keys and waits for text that shows after them.
	step := func(keys, want string) {
		t.Helper()
		from := len(out.String())
		for _, k := range strings.SplitAfter(keys, "\r") {
			_, _ = master.WriteString(k)
			time.Sleep(100 * time.Millisecond)
		}
		for end := time.Now().Add(20 * time.Second); !strings.Contains(out.String()[from:], want); {
			if time.Now().After(end) {
				t.Fatalf("no %q after %q: %q", want, keys, out.String()[from:])
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	step("", "i Iniciar")
	step("i", "Nome do primeiro serviço")
	step("casa", "casa")
	step("\r", "Endereço do serviço")
	step("http://127.0.0.1:8123", "8123")
	step("\r\r", "Conectar aparelho")
	step("\x1b", "Pasta de dados")
	step("\t", "Nenhum aparelho")
	step("\t", "só aparelhos pareados")
	step("n", "Só para quem ainda")
	step(npub+"\r", "npub autorizada")
	step("q", "")
	if err := cmd.Wait(); err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err, out.String())
	}
	<-read
	info, err := os.Stat(filepath.Join(dir, "nsec"))
	if err != nil {
		t.Fatal(err)
	}
	if got := int(info.Sys().(*syscall.Stat_t).Uid); got != owner {
		t.Fatalf("the key belongs to %d, not to the owner of the directory", got)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "config.yaml")); err != nil || !strings.Contains(string(data), npub) {
		t.Fatal("the npub was not saved", err)
	}
}
