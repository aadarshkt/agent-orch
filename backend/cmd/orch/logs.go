package main

// orch logs: follow a trial's event stream.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type streamEvent struct {
	ID     int64     `json:"id"`
	Kind   string    `json:"kind"`
	TS     time.Time `json:"ts"`
	Data   any       `json:"data"`
	Source string    `json:"source"`
	Level  string    `json:"level"`
}

// followLogs prints a trial's events until the server ends the stream,
// reconnecting from the last event seen when the connection drops.
func followLogs(ctx context.Context, w io.Writer, trialID string) error {
	var lastID int64
	failures := 0
	for {
		ended, err := streamOnce(ctx, w, trialID, &lastID)
		if ended || ctx.Err() != nil {
			return nil
		}
		if err != nil {
			var apiErr *apiStatusError
			if errors.As(err, &apiErr) || failures >= 5 {
				return err
			}
		}
		failures++
		time.Sleep(time.Duration(failures) * time.Second)
	}
}

type apiStatusError struct{ err error }

func (e *apiStatusError) Error() string { return e.err.Error() }
func (e *apiStatusError) Unwrap() error { return e.err }

func streamOnce(ctx context.Context, w io.Writer, trialID string, lastID *int64) (ended bool, err error) {
	req, err := newAPIRequest(ctx, http.MethodGet, "/trials/"+url.PathEscape(trialID)+"/events", nil)
	if err != nil {
		return false, &apiStatusError{err}
	}
	if *lastID > 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatInt(*lastID, 10))
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := (&http.Client{}).Do(req) // no timeout: a trial can run for hours
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if err := apiError(resp); err != nil {
		return false, &apiStatusError{err}
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	event := ""
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			event = ""
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
			if event == "end" {
				return true, nil
			}
		case strings.HasPrefix(line, "data: ") && event == "":
			var e streamEvent
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &e) != nil {
				continue
			}
			*lastID = e.ID
			printEvent(w, e)
		}
	}
	return false, scanner.Err()
}

func printEvent(w io.Writer, e streamEvent) {
	clock := e.TS.Local().Format("15:04:05")
	source := e.Source
	if source == "" {
		source = "-"
	}
	switch e.Kind {
	case "log":
		fmt.Fprintf(w, "%s %-7s %v\n", clock, source, e.Data)
	default:
		data, _ := json.Marshal(e.Data)
		level := ""
		if e.Level != "" {
			level = " " + strings.ToUpper(e.Level)
		}
		fmt.Fprintf(w, "%s %-7s [%s%s] %s\n", clock, source, e.Kind, level, data)
	}
}
