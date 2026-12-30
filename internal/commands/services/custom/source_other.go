//go:build !unix

package custom

import "os"

func openLocalSource(path string) (*os.File, error) {
	return os.Open(path)
}
