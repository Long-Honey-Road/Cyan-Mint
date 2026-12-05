package ipc

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func testSocketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "mint-sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "ui.sock")
}

func TestListenRecoversStaleUnixSocket(t *testing.T) {
	path := testSocketPath(t)
	old, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	old.SetUnlinkOnClose(false)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	listener, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	client.Close()
}

func TestListenPreservesActiveSocket(t *testing.T) {
	path := testSocketPath(t)
	listener, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if second, err := Listen(path); err == nil {
		second.Close()
		t.Fatal("second startup replaced the active socket")
	}
	client, err := net.Dial("unix", path)
	if err != nil {
		t.Fatalf("first listener was disconnected: %v", err)
	}
	client.Close()
}

func TestListenPreservesRegularFile(t *testing.T) {
	path := testSocketPath(t)
	if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if listener, err := Listen(path); err == nil {
		listener.Close()
		t.Fatal("listener replaced a regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "keep" {
		t.Fatalf("file changed: %q, err = %v", data, err)
	}
}
