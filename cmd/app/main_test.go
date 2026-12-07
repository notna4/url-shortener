package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"atad-project/internal/storage"
	"atad-project/internal/version"
)

// The marking script reads these fields. If this test fails, the contract is
// broken and the build is not gradeable.
func TestVersionReportsContractFields(t *testing.T) {
	var b strings.Builder
	if err := version.WriteJSON(&b); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	for _, field := range []string{`"app"`, `"version"`, `"commit"`, `"built_at"`} {
		if !strings.Contains(b.String(), field) {
			t.Errorf("version output is missing %s: %s", field, b.String())
		}
	}
}

func setupTestServer(t *testing.T) (*httptest.Server, *http.Client) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "http_test.db")
	store, err := storage.New(dbPath)
	if err != nil {
		t.Fatalf("storage.New: %v", err)
	}

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(newMux(store, log))

	// Do not follow 302 redirects so tests can inspect Location and status code.
	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	t.Cleanup(func() {
		srv.Close()
		_ = store.Close()
	})
	return srv, client
}

func TestCommonContractEndpoints(t *testing.T) {
	srv, client := setupTestServer(t)

	// GET /health
	resp, err := client.Get(srv.URL + "/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /health status = %d, want 200", resp.StatusCode)
	}
	var health map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatalf("decode /health: %v", err)
	}
	if health["status"] != "ok" {
		t.Fatalf("health status = %v, want ok", health["status"])
	}

	// GET /version
	vResp, err := client.Get(srv.URL + "/version")
	if err != nil {
		t.Fatalf("GET /version: %v", err)
	}
	defer vResp.Body.Close()
	if vResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /version status = %d, want 200", vResp.StatusCode)
	}

	// GET /
	rootResp, err := client.Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	defer rootResp.Body.Close()
	if rootResp.StatusCode != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rootResp.StatusCode)
	}
	if ct := rootResp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("GET / Content-Type = %q, want text/html", ct)
	}
}

func TestLinksLifecycleAndAnalytics(t *testing.T) {
	srv, client := setupTestServer(t)

	// 1. Create link with auto-generated code.
	createResp, err := client.Post(srv.URL+"/links", "application/json", strings.NewReader(`{"url":"https://go.dev"}`))
	if err != nil {
		t.Fatalf("POST /links: %v", err)
	}
	defer createResp.Body.Close()
	if createResp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /links status = %d, want 201", createResp.StatusCode)
	}

	var created storage.Link
	if err := json.NewDecoder(createResp.Body).Decode(&created); err != nil {
		t.Fatalf("decode created link: %v", err)
	}
	if len(created.Code) != 7 || created.Visits != 0 || created.LastVisitAt != nil {
		t.Fatalf("unexpected created link: %+v", created)
	}

	// 2. Stats before any visit: visits = 0, last_visit_at = null.
	stats1Resp, err := client.Get(srv.URL + "/links/" + created.Code + "/stats")
	if err != nil {
		t.Fatalf("GET stats: %v", err)
	}
	defer stats1Resp.Body.Close()
	var stats1 storage.LinkStats
	if err := json.NewDecoder(stats1Resp.Body).Decode(&stats1); err != nil {
		t.Fatalf("decode stats1: %v", err)
	}
	if stats1.Visits != 0 || stats1.LastVisitAt != nil {
		t.Fatalf("expected 0 visits before redirect, got %+v", stats1)
	}

	// 3. Redirect GET /{code} -> 302 + Location header.
	redirResp, err := client.Get(srv.URL + "/" + created.Code)
	if err != nil {
		t.Fatalf("GET /{code}: %v", err)
	}
	defer redirResp.Body.Close()
	if redirResp.StatusCode != http.StatusFound {
		t.Fatalf("GET /{code} status = %d, want 302", redirResp.StatusCode)
	}
	if loc := redirResp.Header.Get("Location"); loc != "https://go.dev" {
		t.Fatalf("Location = %q, want https://go.dev", loc)
	}

	// 4. Stats called twice after one visit must keep visits = 1.
	for i := 0; i < 2; i++ {
		sResp, err := client.Get(srv.URL + "/links/" + created.Code + "/stats")
		if err != nil {
			t.Fatalf("GET stats (%d): %v", i, err)
		}
		var s storage.LinkStats
		_ = json.NewDecoder(sResp.Body).Decode(&s)
		_ = sResp.Body.Close()
		if s.Visits != 1 || s.LastVisitAt == nil {
			t.Fatalf("expected visits=1 and non-nil last_visit_at on read %d, got %+v", i, s)
		}
	}

	// 5. GET /links lists created link.
	listResp, err := client.Get(srv.URL + "/links")
	if err != nil {
		t.Fatalf("GET /links: %v", err)
	}
	defer listResp.Body.Close()
	var list []storage.Link
	if err := json.NewDecoder(listResp.Body).Decode(&list); err != nil {
		t.Fatalf("decode /links: %v", err)
	}
	if len(list) != 1 || list[0].Code != created.Code {
		t.Fatalf("unexpected /links list: %+v", list)
	}

	// 6. DELETE /links/{code} returns 204, then 404 afterwards.
	delReq, _ := http.NewRequest(http.MethodDelete, srv.URL+"/links/"+created.Code, nil)
	delResp, err := client.Do(delReq)
	if err != nil {
		t.Fatalf("DELETE /links/{code}: %v", err)
	}
	_ = delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE status = %d, want 204", delResp.StatusCode)
	}

	missingResp, err := client.Get(srv.URL + "/" + created.Code)
	if err != nil {
		t.Fatalf("GET deleted code: %v", err)
	}
	_ = missingResp.Body.Close()
	if missingResp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET deleted code status = %d, want 404", missingResp.StatusCode)
	}

	// 7. POST /reset returns 204.
	resetResp, err := client.Post(srv.URL+"/reset", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /reset: %v", err)
	}
	_ = resetResp.Body.Close()
	if resetResp.StatusCode != http.StatusNoContent {
		t.Fatalf("POST /reset status = %d, want 204", resetResp.StatusCode)
	}
}

func TestValidationAndConcurrentConflict(t *testing.T) {
	srv, client := setupTestServer(t)

	badPayloads := []string{
		`{invalid-json`,
		`{"url":""}`,
		`{"url":"ftp://example.com/file.txt"}`,
		`{"url":"javascript:alert(1)"}`,
		`{"url":"https://example.com","code":"abc"}`,
		`{"url":"https://example.com","code":"too_long_code_123"}`,
		`{"url":"https://example.com","code":"bad-code"}`,
	}

	for _, body := range badPayloads {
		resp, err := client.Post(srv.URL+"/links", "application/json", bytes.NewBufferString(body))
		if err != nil {
			t.Fatalf("POST bad payload %s: %v", body, err)
		}
		var errBody map[string]string
		_ = json.NewDecoder(resp.Body).Decode(&errBody)
		_ = resp.Body.Close()

		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("payload %s status = %d, want 400", body, resp.StatusCode)
		}
		if errBody["error"] != "validation" || errBody["message"] == "" {
			t.Fatalf("unexpected error payload for %s: %+v", body, errBody)
		}
	}

	// Two concurrent requests for the same custom code: one must get 201 and one 409.
	var wg sync.WaitGroup
	statuses := make(chan int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := client.Post(srv.URL+"/links", "application/json", strings.NewReader(`{"url":"https://example.com","code":"race2026"}`))
			if err != nil {
				t.Errorf("concurrent POST: %v", err)
				return
			}
			_ = resp.Body.Close()
			statuses <- resp.StatusCode
		}()
	}
	wg.Wait()
	close(statuses)

	var got201, got409 int
	for st := range statuses {
		switch st {
		case http.StatusCreated:
			got201++
		case http.StatusConflict:
			got409++
		default:
			t.Fatalf("unexpected concurrent status: %d", st)
		}
	}
	if got201 != 1 || got409 != 1 {
		t.Fatalf("expected one 201 and one 409, got 201=%d, 409=%d", got201, got409)
	}
}