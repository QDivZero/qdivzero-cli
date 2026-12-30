package custom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (api devAPI) watch(ctx context.Context, path string, out devOutput) error {
	active, err := api.activeSource(ctx)
	if err != nil {
		return err
	}
	downloaded, err := downloadIfMissing(path, active.body)
	if err != nil {
		return fmt.Errorf("download active source: %w", err)
	}
	if downloaded {
		if err := out.emit("downloaded", fmt.Sprintf("Downloaded active source to %q", path), ""); err != nil {
			return err
		}
	}
	if err := out.emit("watching", fmt.Sprintf("Watching %q for changes", path), ""); err != nil {
		return err
	}

	const scanInterval = 300 * time.Millisecond
	revision, lastAttempt := active.etag, active.etag
	var observed, lastReadError string
	delay := scanInterval
	for {
		if err := wait(ctx, delay); err != nil {
			return err
		}
		delay = scanInterval
		source, err := readLocalSource(path)
		if err != nil {
			if err.Error() != lastReadError {
				fmt.Fprintf(out.stderr, "Waiting for %q: %v\n", path, err)
			}
			lastReadError, observed = err.Error(), ""
			continue
		}
		lastReadError = ""
		candidate := sourceRevision(source)
		if candidate == revision {
			lastAttempt = candidate
		}
		if candidate == lastAttempt || candidate != observed {
			observed = candidate
			continue
		}

		resp, err := api.request(ctx, http.MethodPut, "", revision, source)
		if err != nil {
			return fmt.Errorf("could not confirm the update; check the active source before reconnecting: %w", err)
		}
		switch resp.status {
		case http.StatusOK:
			var result struct {
				SHA256 string `json:"sha256"`
			}
			if err := json.Unmarshal(resp.body, &result); err != nil ||
				resp.etag != candidate || result.SHA256 != strings.Trim(candidate, `"`) {
				return errors.New("the Dev API did not confirm the uploaded revision; check the active source before reconnecting")
			}
			revision, lastAttempt = resp.etag, candidate
			if err := out.emit("synced", fmt.Sprintf("Synced %q", path), ""); err != nil {
				return err
			}
		case http.StatusUnprocessableEntity:
			var result struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(resp.body, &result)
			if detail := api.safeText(result.Error); detail != "" {
				fmt.Fprintf(out.stderr, "Update rejected: %s\n", detail)
			} else {
				fmt.Fprintln(out.stderr, "Update rejected (HTTP 422); fix the local source and save again.")
			}
			lastAttempt = candidate
		case http.StatusServiceUnavailable:
			fmt.Fprintln(out.stderr, "Dev worker temporarily unavailable; retrying.")
			delay = 3 * time.Second
		default:
			return statusError("upload source", resp.status)
		}
	}
}

func downloadIfMissing(path string, source []byte) (bool, error) {
	if _, err := os.Lstat(path); err == nil {
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}

	// Link the completed download into place so a file that appears while
	// it is being written is never overwritten or partially replaced.
	temp, err := os.CreateTemp(filepath.Dir(path), ".qdivzero-dev-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(temp.Name())
	_, writeErr := temp.Write(source)
	closeErr := temp.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return false, err
	}
	if err := os.Link(temp.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return false, nil
		}
		// Some filesystems (such as exFAT) support exclusive creation but not
		// hard links. The fallback still leaves a concurrent file untouched.
		created, writeErr := writeExclusiveDownload(path, source)
		if writeErr != nil {
			return false, errors.Join(err, writeErr)
		}
		return created, nil
	}
	return true, nil
}

func writeExclusiveDownload(path string, source []byte) (bool, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	created, _ := file.Stat()
	_, writeErr := file.Write(source)
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		if current, statErr := os.Lstat(path); statErr == nil && created != nil && os.SameFile(created, current) {
			err = errors.Join(err, os.Remove(path))
		}
		return false, err
	}
	return true, nil
}

func readLocalSource(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular file")
	}
	file, err := openLocalSource(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return nil, errors.New("file changed while opening")
	}
	source, err := io.ReadAll(io.LimitReader(file, maxSourceBytes+1))
	if err != nil {
		return nil, err
	}
	if len(source) == 0 || len(source) > maxSourceBytes {
		return nil, errors.New("expected a file between 1 byte and 1 MiB")
	}
	return source, nil
}
