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
	"strings"
	"time"
	"unicode"
)

const maxSourceBytes = 1 << 20

type devAPI struct {
	endpoint string
	token    string
	client   *http.Client
}

func newDevAPI(baseURL, deploymentID, token string) devAPI {
	return devAPI{
		endpoint: strings.TrimRight(baseURL, "/") + "/v1/custom/" + deploymentID + "/__qdivzero/dev",
		token:    token,
		client: &http.Client{
			Timeout: 60 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

type devResponse struct {
	status int
	etag   string
	body   []byte
}

func (api devAPI) request(ctx context.Context, method, suffix, revision string, source []byte) (devResponse, error) {
	req, err := http.NewRequestWithContext(ctx, method, api.endpoint+suffix, bytes.NewReader(source))
	if err != nil {
		return devResponse{}, api.requestError(ctx, err)
	}
	req.Header.Set("Authorization", "Bearer "+api.token)
	req.Header.Set("Content-Type", "text/plain")
	if revision != "" {
		req.Header.Set("If-Match", revision)
	}

	resp, err := api.client.Do(req)
	if err != nil {
		return devResponse{}, api.requestError(ctx, err)
	}
	defer resp.Body.Close()
	result := devResponse{status: resp.StatusCode, etag: resp.Header.Get("ETag")}
	switch resp.StatusCode {
	case http.StatusOK, http.StatusAccepted, http.StatusUnprocessableEntity:
	default:
		return result, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSourceBytes+1))
	if err == nil && len(body) > maxSourceBytes {
		err = errors.New("Dev API response exceeds 1 MiB")
	}
	if err != nil {
		// A rejected edit remains rejected even without a readable diagnostic.
		if resp.StatusCode == http.StatusUnprocessableEntity && ctx.Err() == nil {
			return result, nil
		}
		return devResponse{}, api.requestError(ctx, err)
	}
	result.body = body
	return result, nil
}

func (api devAPI) requestError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// HTTP errors can include untrusted response text, such as a bad redirect.
	return errors.New(api.safeText(err.Error()))
}

func sourceRevision(source []byte) string {
	return fmt.Sprintf(`"%x"`, sha256.Sum256(source))
}

func (api devAPI) activeSource(ctx context.Context) (devResponse, error) {
	resp, err := api.request(ctx, http.MethodGet, "", "", nil)
	if err != nil {
		return devResponse{}, fmt.Errorf("read active source: %w", err)
	}
	if resp.status != http.StatusOK {
		return devResponse{}, statusError("read active source", resp.status)
	}
	if resp.etag != sourceRevision(resp.body) {
		return devResponse{}, errors.New("active source did not match its ETag")
	}
	return resp, nil
}

func statusError(operation string, status int) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return fmt.Errorf("%s (HTTP %d): check the deployment ID, Dev mode, and Dev token", operation, status)
	case http.StatusPreconditionFailed:
		return fmt.Errorf("%s (HTTP 412): the remote source changed; reconcile your edits before reconnecting", operation)
	default:
		return fmt.Errorf("%s (HTTP %d)", operation, status)
	}
}

func (api devAPI) safeText(value string) string {
	value = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) || r == '\n' {
			return r
		}
		return -1
	}, value)
	return strings.TrimSpace(strings.ReplaceAll(value, api.token, "[redacted]"))
}

type reloadStatus struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Error string `json:"error"`
}

func (api devAPI) forceReload(ctx context.Context, out devOutput) error {
	source, err := api.activeSource(ctx)
	if err != nil {
		return err
	}
	resp, err := api.request(ctx, http.MethodPost, "/reload", source.etag, nil)
	if err != nil {
		return fmt.Errorf("request reload: %w", err)
	}
	if resp.status == http.StatusConflict {
		return errors.New("a reload is already running (HTTP 409)")
	}
	if resp.status != http.StatusAccepted {
		return statusError("request reload", resp.status)
	}
	var accepted reloadStatus
	if err := json.Unmarshal(resp.body, &accepted); err != nil || accepted.ID == "" {
		return errors.New("reload was accepted but no valid operation ID was returned")
	}
	displayID := api.safeText(accepted.ID)
	if err := out.emit("reloading", "Rerunning setup on the active remote source", displayID); err != nil {
		return err
	}
	for {
		if err := wait(ctx, 2*time.Second); err != nil {
			return err
		}
		result, err := api.request(ctx, http.MethodGet, "/reload", "", nil)
		if err != nil {
			return fmt.Errorf("check reload operation: %w", err)
		}
		switch result.status {
		case http.StatusOK:
			var operation reloadStatus
			if err := json.Unmarshal(result.body, &operation); err != nil || operation.ID == "" || operation.State == "" {
				return errors.New("invalid reload status response")
			}
			if operation.ID != accepted.ID {
				return errors.New("another reload superseded this operation")
			}
			switch operation.State {
			case "ready":
				return out.emit("ready", "Setup completed", displayID)
			case "failed":
				if detail := api.safeText(operation.Error); detail != "" {
					return fmt.Errorf("setup failed: %s", detail)
				}
				return errors.New("setup failed")
			}
		case http.StatusServiceUnavailable:
			// The worker can be temporarily unavailable while reloading.
		default:
			return statusError("check reload operation", result.status)
		}
	}
}

func wait(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
