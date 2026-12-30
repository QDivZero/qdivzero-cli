package custom

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QDivZero/qdivzero-cli/internal/commands"
	"github.com/spf13/cobra"
)

const (
	deploymentID = "80e21b86-3deb-4ea3-a51d-ebda22b0428d"
	devToken     = "dev-test-token"
)

func testSourcePath() string {
	return "/v1/custom/" + deploymentID + "/__qdivzero/dev"
}

func testETag(source string) string {
	return fmt.Sprintf(`"%x"`, sha256.Sum256([]byte(source)))
}

func checkDevRequest(t *testing.T, r *http.Request, method, path, etag string) {
	t.Helper()
	if r.Method != method || r.URL.Path != path {
		t.Errorf("request = %s %s, want %s %s", r.Method, r.URL.Path, method, path)
	}
	if got := r.Header.Get("Authorization"); got != "Bearer "+devToken {
		t.Errorf("expected Dev bearer authentication")
	}
	if r.Header.Get("Cookie") != "" || r.Header.Get("X-Private-Beta-Token") != "" {
		t.Error("unexpected account credentials")
	}
	if r.Header.Get("Content-Type") != "text/plain" {
		t.Error("expected the Custom Dev content type")
	}
	if got := r.Header.Get("If-Match"); got != etag {
		t.Errorf("If-Match = %q, want %q", got, etag)
	}
}

func serveSource(w http.ResponseWriter, source string) {
	w.Header().Set("ETag", testETag(source))
	io.WriteString(w, source)
}

func acceptSource(w http.ResponseWriter, source string) {
	w.Header().Set("ETag", testETag(source))
	fmt.Fprintf(w, `{"sha256":%s}`, testETag(source))
}

func runDevCommand(ctx context.Context, baseURL string, stdout, stderr io.Writer, args ...string) error {
	root := &cobra.Command{Use: "qdivzero", SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().Bool("json", false, "")
	root.AddCommand(New(&commands.Deps{
		BaseURL: baseURL,
		Stdin:   strings.NewReader(""),
		Stdout:  stdout,
		Stderr:  stderr,
	}))
	root.SetArgs(append([]string{"custom", "dev"}, args...))
	return root.ExecuteContext(ctx)
}

func TestDevDownloadsMissingSourceAndCanCancelWatch(t *testing.T) {
	t.Setenv("QDIV0_DEV_TOKEN", devToken)
	const source = "print('active')\n"
	path := filepath.Join(t.TempDir(), "local.py")
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		checkDevRequest(t, r, http.MethodGet, testSourcePath(), "")
		serveSource(w, source)
	}))
	defer server.Close()

	stdout := &cancelOnText{match: `"event":"downloaded"`, cancel: cancel}
	var stderr bytes.Buffer
	if err := runDevCommand(ctx, server.URL, stdout, &stderr, strings.ToUpper(deploymentID), path, "--json"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != source {
		t.Fatalf("local source = %q, err = %v", data, err)
	}
	var event struct{ Event string }
	if err := json.NewDecoder(&stdout.Buffer).Decode(&event); err != nil || event.Event != "downloaded" {
		t.Fatalf("download event = %+v, err = %v", event, err)
	}
}

func TestDevUploadsExistingEditsAndStopsOnStaleRevision(t *testing.T) {
	t.Setenv("QDIV0_DEV_TOKEN", devToken)
	const remote, local, next = "remote\n", "local\n", "next\n"
	path := filepath.Join(t.TempDir(), "app.py")
	if err := os.WriteFile(path, []byte(local), 0600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			checkDevRequest(t, r, http.MethodGet, testSourcePath(), "")
			serveSource(w, remote)
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		switch string(data) {
		case local:
			checkDevRequest(t, r, http.MethodPut, testSourcePath(), testETag(remote))
			if err := os.WriteFile(path, []byte(next), 0600); err != nil {
				t.Error(err)
			}
			acceptSource(w, local)
		case next:
			checkDevRequest(t, r, http.MethodPut, testSourcePath(), testETag(local))
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusPreconditionFailed)
		default:
			t.Errorf("unexpected upload %q", data)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	err := runDevCommand(ctx, server.URL, &stdout, &stderr, deploymentID, path)
	if err == nil || !strings.Contains(err.Error(), "reconcile") {
		t.Fatalf("expected a stale-revision error, got %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != next {
		t.Fatalf("local edit was not preserved: %q, %v", data, err)
	}
}

func TestDevRetriesUnavailableWorkerAndAcceptsARejectedEditsFix(t *testing.T) {
	t.Setenv("QDIV0_DEV_TOKEN", devToken)
	const remote, invalid, fixed = "remote\n", "invalid\n", "fixed\n"
	path := filepath.Join(t.TempDir(), "app.py")
	if err := os.WriteFile(path, []byte(invalid), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			serveSource(w, remote)
			return
		}
		checkDevRequest(t, r, http.MethodPut, testSourcePath(), testETag(remote))
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		switch attempts.Add(1) {
		case 1:
			if string(data) != invalid {
				t.Errorf("first upload = %q", data)
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		case 2:
			if string(data) != invalid {
				t.Errorf("retried upload = %q", data)
			}
			if err := os.WriteFile(path, []byte(fixed), 0600); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprintf(w, `{"error":"syntax error \u001b[31m %s"}`, devToken)
		case 3:
			if string(data) != fixed {
				t.Errorf("fixed upload = %q", data)
			}
			acceptSource(w, fixed)
		default:
			t.Errorf("unexpected repeat upload %q", data)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	stdout := &cancelOnText{match: "synced", cancel: cancel}
	var stderr bytes.Buffer
	if err := runDevCommand(ctx, server.URL, stdout, &stderr, deploymentID, path, "--json"); err != nil {
		t.Fatal(err)
	}
	if got := stderr.String(); !strings.Contains(got, "syntax error") || strings.ContainsRune(got, '\x1b') || strings.Contains(got, devToken) {
		t.Fatalf("unexpected diagnostics: %q", got)
	}
	if !strings.Contains(stdout.String(), `"event":"synced"`) {
		t.Fatalf("missing success event: %q", stdout.String())
	}
}

type cancelOnText struct {
	bytes.Buffer
	match  string
	cancel context.CancelFunc
}

func (out *cancelOnText) Write(data []byte) (int, error) {
	n, err := out.Buffer.Write(data)
	if strings.Contains(string(data), out.match) {
		out.cancel()
	}
	return n, err
}

func TestDevForceReload(t *testing.T) {
	t.Setenv("QDIV0_DEV_TOKEN", devToken)
	for _, tt := range []struct {
		name               string
		temporarilyOffline bool
		result             string
		wantError          string
	}{
		{name: "ready after temporary outage", temporarilyOffline: true, result: `{"id":"op1","state":"ready"}`},
		{name: "setup fails", result: `{"id":"op1","state":"failed","error":"model missing"}`, wantError: "model missing"},
		{name: "superseded", result: `{"id":"op2","state":"ready"}`, wantError: "another reload"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			const remote = "active\n"
			var polls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == testSourcePath() {
					checkDevRequest(t, r, http.MethodGet, testSourcePath(), "")
					serveSource(w, remote)
					return
				}
				if r.Method == http.MethodPost {
					checkDevRequest(t, r, http.MethodPost, testSourcePath()+"/reload", testETag(remote))
					w.WriteHeader(http.StatusAccepted)
					io.WriteString(w, `{"id":"op1","state":"running"}`)
					return
				}
				checkDevRequest(t, r, http.MethodGet, testSourcePath()+"/reload", "")
				if polls.Add(1) == 1 && tt.temporarilyOffline {
					w.Header().Set("Content-Length", "100")
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				io.WriteString(w, tt.result)
			}))
			defer server.Close()

			var stdout, stderr bytes.Buffer
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			err := runDevCommand(ctx, server.URL, &stdout, &stderr, deploymentID, "--force-reload", "--json")
			if tt.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantError) {
					t.Fatalf("want error %q, got %v", tt.wantError, err)
				}
				return
			}
			if err != nil || !strings.Contains(stdout.String(), `"event":"ready"`) {
				t.Fatalf("want ready event, got %q; error = %v", stdout.String(), err)
			}
		})
	}
}

func TestDevForceReloadCancellationIsNotSuccess(t *testing.T) {
	t.Setenv("QDIV0_DEV_TOKEN", devToken)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == testSourcePath():
			serveSource(w, "active\n")
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusAccepted)
			io.WriteString(w, `{"id":"op1","state":"running"}`)
		default:
			t.Error("unexpected status request after cancellation")
			io.WriteString(w, `{"id":"op1","state":"ready"}`)
		}
	}))
	defer server.Close()

	stdout := &cancelOnText{match: `"event":"reloading"`, cancel: cancel}
	err := runDevCommand(ctx, server.URL, stdout, io.Discard, deploymentID, "--force-reload", "--json")
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "setup was not confirmed") {
		t.Fatalf("want an unconfirmed reload error, got %v", err)
	}
}

func TestDevTokenIsNotForwardedOnRedirect(t *testing.T) {
	t.Setenv("QDIV0_DEV_TOKEN", devToken)
	redirected := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unexpected redirect to another server")
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer redirected.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, redirected.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()

	err := runDevCommand(t.Context(), server.URL, io.Discard, io.Discard, deploymentID, "--force-reload")
	if err == nil || !strings.Contains(err.Error(), "HTTP 307") {
		t.Fatalf("expected a redirect error, got %v", err)
	}
}

func TestDevTokenIsNotPrintedOnMalformedRedirect(t *testing.T) {
	t.Setenv("QDIV0_DEV_TOKEN", devToken)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "://"+devToken)
		w.WriteHeader(http.StatusTemporaryRedirect)
	}))
	defer server.Close()

	err := runDevCommand(t.Context(), server.URL, io.Discard, io.Discard, deploymentID, "--force-reload")
	if err == nil || !strings.Contains(err.Error(), "read active source") {
		t.Fatalf("want a source read error, got %v", err)
	}
	if strings.Contains(err.Error(), devToken) {
		t.Fatal("Dev token appeared in the error")
	}
}

func TestDevRejectionKeepsStatusWithOversizedDiagnostic(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		io.WriteString(w, strings.Repeat("x", maxSourceBytes+1))
	}))
	defer server.Close()

	api := newDevAPI(server.URL, deploymentID, devToken)
	resp, err := api.request(t.Context(), http.MethodPut, "", testETag("active\n"), []byte("edited\n"))
	if err != nil || resp.status != http.StatusUnprocessableEntity || len(resp.body) != 0 {
		t.Fatalf("want status 422 without a diagnostic, got status %d, %d bytes, err = %v", resp.status, len(resp.body), err)
	}
}

func TestDevRequiresTokenWithNoninteractiveInput(t *testing.T) {
	t.Setenv("QDIV0_DEV_TOKEN", "")
	err := runDevCommand(t.Context(), "", io.Discard, io.Discard, deploymentID)
	if err == nil || !strings.Contains(err.Error(), "QDIV0_DEV_TOKEN") {
		t.Fatalf("expected a Dev token error, got %v", err)
	}
}

func TestExclusiveDownloadKeepsExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.py")
	created, err := writeExclusiveDownload(path, []byte("first\n"))
	if err != nil || !created {
		t.Fatalf("first download created = %t, err = %v", created, err)
	}
	created, err = writeExclusiveDownload(path, []byte("replacement\n"))
	if err != nil || created {
		t.Fatalf("second download created = %t, err = %v", created, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "first\n" {
		t.Fatalf("existing file = %q, err = %v", data, err)
	}
}
