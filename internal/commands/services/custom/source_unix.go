//go:build unix

package custom

import (
	"os"
	"syscall"
)

func openLocalSource(path string) (*os.File, error) {
	// The path may change between Lstat and OpenFile. A substituted FIFO must
	// not block startup, and a substituted symlink must not be followed.
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
