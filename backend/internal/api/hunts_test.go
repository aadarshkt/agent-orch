package api

import (
	"net/http"
	"strings"
	"testing"
)

func huntRequest() map[string]any {
	return map[string]any{"spec": map[string]any{
		"name": "h",
		"target": map[string]any{
			"repo": "https://example.invalid/r.git", "ref": strings.Repeat("a", 40), "image": "t:vuln",
			"oracle": "crash", "entrypoints": map[string]any{"run": []any{"/bin/t", "{input}"}},
		},
		"focuses":  []any{map[string]any{"id": "f1", "prompt": "p"}, map[string]any{"id": "f2", "prompt": "q"}},
		"runtimes": []any{map[string]any{"name": "rt", "image": "agent:1"}},
		"hunters":  []any{map[string]any{"name": "h", "runtime": "rt", "models": []any{"m1", "m2"}}},
		"verify":   map[string]any{"runtime": "rt", "model": "m1"},
		"sandbox":  map[string]any{"network": "none"},
	}}
}

func TestHuntRoutes(t *testing.T) {
	w := newAPIWorld(t)
	key := w.key("acme", "member")
	other := w.key("globex", "owner")

	var created HuntOut
	if code := w.do(http.MethodPost, "/hunts", key, huntRequest(), &created); code != http.StatusCreated {
		t.Fatalf("POST /hunts: %d", code)
	}
	if created.Phase != "hunting" || created.Hunt == nil || created.Hunt.Counts.Queued != 4 {
		t.Fatalf("created: %+v", created)
	}

	var detail HuntDetail
	if code := w.do(http.MethodGet, "/hunts/"+created.ID.String(), key, nil, &detail); code != http.StatusOK {
		t.Fatalf("GET /hunts/{id}: %d", code)
	}
	if detail.Name != "h" || len(detail.Issues) != 0 || detail.Spec["name"] != "h" {
		t.Fatalf("detail: %+v", detail)
	}
	var list []HuntOut
	if w.do(http.MethodGet, "/hunts", key, nil, &list); len(list) != 1 {
		t.Fatalf("list: %+v", list)
	}

	// Another tenant can't see it, list it or cancel it.
	if code := w.do(http.MethodGet, "/hunts/"+created.ID.String(), other, nil, nil); code != http.StatusNotFound {
		t.Fatalf("other tenant GET: %d", code)
	}
	if w.do(http.MethodGet, "/hunts", other, nil, &list); len(list) != 0 {
		t.Fatalf("other tenant list: %+v", list)
	}
	if code := w.do(http.MethodPost, "/hunts/"+created.ID.String()+"/cancel", other, nil, nil); code != http.StatusNotFound {
		t.Fatalf("other tenant cancel: %d", code)
	}

	var cancelled HuntOut
	if code := w.do(http.MethodPost, "/hunts/"+created.ID.String()+"/cancel", key, nil, &cancelled); code != http.StatusAccepted {
		t.Fatalf("cancel: %d", code)
	}
	if cancelled.Phase != "cancelled" || cancelled.Hunt.Counts.Cancelled != 4 {
		t.Fatalf("cancelled: %+v", cancelled)
	}
}

func TestInvalidHuntIs422(t *testing.T) {
	w := newAPIWorld(t)
	req := huntRequest()
	req["spec"].(map[string]any)["target"].(map[string]any)["ref"] = "main"
	if code := w.do(http.MethodPost, "/hunts", w.key("acme", "member"), req, nil); code != http.StatusUnprocessableEntity {
		t.Fatalf("want 422, got %d", code)
	}
}
