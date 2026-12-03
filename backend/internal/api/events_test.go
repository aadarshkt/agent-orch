package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// trialWithEvents submits hello and returns one trial id, with n log events
// and a model call.
func (w *apiWorld) trialWithEvents(key string, n int) uuid.UUID {
	w.t.Helper()
	var created ExperimentOut
	if code := w.do("POST", "/experiments", key, helloRequest, &created); code != http.StatusCreated {
		w.t.Fatalf("submit: %d", code)
	}
	ctx := context.Background()
	var trialID, tenantID uuid.UUID
	if err := w.pool.QueryRow(ctx, `SELECT id, tenant_id FROM trials WHERE experiment_id = $1 LIMIT 1`, created.ID).Scan(&trialID, &tenantID); err != nil {
		w.t.Fatal(err)
	}
	for i := range n {
		if _, err := w.pool.Exec(ctx, `INSERT INTO trial_events (tenant_id, trial_id, seq, ts, kind, data)
			VALUES ($1, $2, $3, now(), 'log', $4)`, tenantID, trialID, i, map[string]any{"message": "line", "source": "agent"}); err != nil {
			w.t.Fatal(err)
		}
	}
	for _, seq := range []int{1, 0} {
		if _, err := w.pool.Exec(ctx, `INSERT INTO llm_calls (tenant_id, trial_id, seq, provider, model, started_at, duration_ms, status_code)
			VALUES ($1, $2, $3, 'anthropic', 'm', now(), 5, 200)`, tenantID, trialID, seq); err != nil {
			w.t.Fatal(err)
		}
	}
	return trialID
}

type sseEvent struct {
	ID     int64  `json:"id"`
	Kind   string `json:"kind"`
	Data   any    `json:"data"`
	Source string `json:"source"`
}

// readStream reads events until the server ends the stream.
func readStream(t *testing.T, srv *httptest.Server, path, key, lastID string) []sseEvent {
	t.Helper()
	req, _ := http.NewRequest("GET", srv.URL+path, nil)
	req.Header.Set("Authorization", "Bearer "+key)
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	var out []sseEvent
	scanner := bufio.NewScanner(resp.Body)
	ended := false
	for scanner.Scan() {
		line := scanner.Text()
		if line == "event: end" {
			ended = true
		}
		if data, ok := strings.CutPrefix(line, "data: "); ok && !ended {
			var e sseEvent
			if err := json.Unmarshal([]byte(data), &e); err != nil {
				t.Fatalf("bad event %q: %v", data, err)
			}
			out = append(out, e)
		}
	}
	if !ended {
		t.Fatal("the stream must end with an end event once the trial is finished")
	}
	return out
}

func TestEventsReplayThenEndWhenTheTrialIsDone(t *testing.T) {
	w := newAPIWorld(t)
	key := w.key("acme", "member")
	trialID := w.trialWithEvents(key, 3)
	srv := httptest.NewServer(w.handler)
	defer srv.Close()

	// Finish the trial a moment after the stream starts, with one more event.
	go func() {
		time.Sleep(1500 * time.Millisecond)
		ctx := context.Background()
		_, _ = w.pool.Exec(ctx, `INSERT INTO trial_events (tenant_id, trial_id, seq, ts, kind, data)
			SELECT tenant_id, id, 3, now(), 'status', '{"status": "succeeded", "source": "runner"}' FROM trials WHERE id = $1`, trialID)
		_, _ = w.pool.Exec(ctx, `UPDATE trials SET status = 'succeeded' WHERE id = $1`, trialID)
	}()
	path := "/trials/" + trialID.String() + "/events"
	all := readStream(t, srv, path, key, "")
	if len(all) != 4 || all[0].Kind != "log" || all[0].Data != "line" || all[0].Source != "agent" || all[3].Kind != "status" {
		t.Fatalf("events = %+v", all)
	}
	// Reconnecting with Last-Event-ID replays only what came after it.
	rest := readStream(t, srv, path, key, strings.TrimSpace(jsonNumber(all[1].ID)))
	if len(rest) != 2 || rest[0].ID != all[2].ID {
		t.Fatalf("after %d: %+v", all[1].ID, rest)
	}
}

func jsonNumber(n int64) string { raw, _ := json.Marshal(n); return string(raw) }

func TestLLMCallsInSeqOrderAndTenantScoped(t *testing.T) {
	w := newAPIWorld(t)
	key := w.key("acme", "member")
	trialID := w.trialWithEvents(key, 0)
	var calls []LLMCallOut
	if code := w.do("GET", "/trials/"+trialID.String()+"/llm-calls", key, nil, &calls); code != 200 {
		t.Fatalf("status %d", code)
	}
	if len(calls) != 2 || calls[0].Seq != 0 || calls[1].Seq != 1 {
		t.Fatalf("calls = %+v", calls)
	}
	other := w.key("other", "member")
	for _, path := range []string{"/llm-calls", "/events"} {
		if code := w.do("GET", "/trials/"+trialID.String()+path, other, nil, nil); code != http.StatusNotFound {
			t.Fatalf("%s for another tenant: %d", path, code)
		}
	}
}
