package main

// The orch CLI's side of the API: requests with ORCH_API_KEY, errors from
// the API's {"detail": ...} bodies, and the response shapes it prints.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/aadarshkt/agent-orch/backend/internal/api"
	"github.com/aadarshkt/agent-orch/backend/internal/todo"
)

var httpClient = &http.Client{Timeout: 60 * time.Second}

func apiKey() (string, error) {
	key := os.Getenv("ORCH_API_KEY")
	if key == "" {
		return "", errors.New("ORCH_API_KEY is not set (`orch admin bootstrap` prints one)")
	}
	return key, nil
}

// newAPIRequest builds an authenticated request to the API.
func newAPIRequest(ctx context.Context, method, path string, body any) (*http.Request, error) {
	key, err := apiKey()
	if err != nil {
		return nil, err
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, apiURL()+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// callAPI sends a request and decodes a 2xx JSON answer into out (when not
// nil). Any other answer is an error carrying the API's detail.
func callAPI(ctx context.Context, method, path string, body, out any) error {
	req, err := newAPIRequest(ctx, method, path, body)
	if err != nil {
		return err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("API at %s: %w", apiURL(), err)
	}
	defer resp.Body.Close()
	if err := apiError(resp); err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// apiError is nil for a 2xx answer, else an error with the API's detail.
func apiError(resp *http.Response) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var body struct {
		Detail string `json:"detail"`
	}
	detail := string(raw)
	if json.Unmarshal(raw, &body) == nil && body.Detail != "" {
		detail = body.Detail
	}
	if resp.StatusCode == http.StatusNotImplemented {
		return fmt.Errorf("%w: %s", todo.ErrNotBuilt, detail)
	}
	return fmt.Errorf("%s %s: %s: %s", resp.Request.Method, resp.Request.URL.Path, resp.Status, detail)
}

// active is how many trials haven't finished.
func active(c api.StatusCounts) int { return c.Queued + c.Leased + c.Running }

func formatCounts(c api.StatusCounts) string {
	return fmt.Sprintf("queued %d  leased %d  running %d  succeeded %d  failed %d  cancelled %d",
		c.Queued, c.Leased, c.Running, c.Succeeded, c.Failed, c.Cancelled)
}
