//go:build darwin || linux

package custom

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestOpenLocalSourceDoesNotBlockOnFIFOOrFollowSymlink(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	opened := make(chan error, 1)
	go func() {
		file, err := openLocalSource(fifo)
		if err == nil {
			err = file.Close()
		}
		opened <- err
	}()
	select {
	case err := <-opened:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("opening the FIFO blocked")
	}

	filePath := filepath.Join(dir, "app.py")
	if err := os.WriteFile(filePath, []byte("def app(): pass\n"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.py")
	if err := os.Symlink(filePath, link); err != nil {
		t.Fatal(err)
	}
	if file, err := openLocalSource(link); err == nil {
		file.Close()
		t.Fatal("the symlink was followed")
	}
}
