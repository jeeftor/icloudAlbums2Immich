package syncapp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jeeftor/icloudAlbums2Immich/internal/icloud"
)

// TestStopSync keeps the worker locked during cancellation and verifies resume.
func TestStopSync(t *testing.T) {
	e, source, remote := newFixture(t, "mirror")
	source.items = icloud.Snapshot{photo("one", "first.jpg"), photo("two", "second.jpg")}
	e.cfg.PublicOrigin = "https://dashboard.example.org"
	downloading := make(chan struct{})
	canceled := make(chan struct{})
	cleanup := make(chan struct{})
	transport := e.apple.Transport
	e.apple.Transport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/second.jpg" {
			close(downloading)
			<-r.Context().Done()
			close(canceled)
			<-cleanup
			return nil, r.Context().Err()
		}
		return transport.RoundTrip(r)
	})
	d := &dashboard{engine: e, ctx: t.Context()}
	cleanupReleased := false
	t.Cleanup(d.wg.Wait)
	t.Cleanup(func() {
		if run := d.activitySnapshot(); run != nil {
			run.cancel(errSyncStopped)
		}
		if !cleanupReleased {
			close(cleanup)
		}
	})
	handler := d.handler()
	post := func(route, origin string, fields url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, route, strings.NewReader(fields.Encode()))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	waitForSignal := func(ch <-chan struct{}, label string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for %s", label)
		}
	}
	origin := e.cfg.PublicOrigin
	if w := post("/sync", origin, url.Values{"album": {"test"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("start sync: %d", w.Code)
	}
	waitForSignal(downloading, "second download")
	status := configRequest(handler, http.MethodGet, "/api/run", "", "", "")
	var active runActivity
	if err := json.Unmarshal(status.Body.Bytes(), &active); err != nil || active.Scope != "test" ||
		active.Stage != "Syncing media" || active.Done != 1 || active.Total != 2 || active.Preview || active.Percent == nil || *active.Percent != 50 {
		t.Fatalf("unexpected live progress: %+v, %v", active, err)
	}
	page := configRequest(handler, http.MethodGet, "/", "", "", "")
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `<progress aria-label="Current stage progress" max="100" value="50">`) ||
		!strings.Contains(page.Body.String(), "1 of 2 items") {
		t.Fatalf("dashboard did not render the active progress: %d", page.Code)
	}
	stop := url.Values{"run_id": {active.ID}}
	if w := post("/stop", "https://another.example.org", stop); w.Code != http.StatusForbidden {
		t.Fatalf("stop accepted a foreign origin: %d", w.Code)
	}
	if w := post("/stop", origin, url.Values{"run_id": {"old-run"}}); w.Code != http.StatusConflict {
		t.Fatalf("stop accepted a stale run ID: %d", w.Code)
	}
	if w := post("/stop", origin, stop); w.Code != http.StatusSeeOther {
		t.Fatalf("stop failed: %d", w.Code)
	}
	waitForSignal(canceled, "canceled download")
	if run := d.activitySnapshot(); run == nil || !run.Stopping || d.start("test") {
		t.Fatal("worker became available before cleanup finished")
	}
	close(cleanup)
	cleanupReleased = true
	d.wg.Wait()
	log := configRequest(handler, http.MethodGet, "/logs", "", "", "")
	if log.Code != http.StatusOK || !strings.Contains(log.Body.String(), "Stopped") ||
		!strings.Contains(log.Body.String(), "1 uploaded · 0 reused · 1 attached") || len(remote.members) != 1 {
		t.Fatalf("stopped result did not preserve completed work: %d", log.Code)
	}
	e.apple.Transport = transport
	resumed := runOK(t, e, false)
	if resumed.Uploaded != 1 || resumed.Reused != 1 || resumed.Detached != 0 || len(remote.members) != 2 {
		t.Fatalf("resume did not reuse the completed item: %+v", resumed)
	}
}
