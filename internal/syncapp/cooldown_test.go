package syncapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jeeftor/icloudAlbums2Immich/internal/icloud"
)

// expireCooldown moves a fixture past the wait while retaining the failure streak.
func expireCooldown(t *testing.T, path string) {
	t.Helper()
	cooldown, err := readCooldown(path)
	if err != nil || cooldown.Until.IsZero() {
		t.Fatalf("expected a saved cooldown: %+v %v", cooldown, err)
	}
	cooldown.Until = time.Now().Add(-time.Minute)
	raw, err := json.Marshal(cooldown)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

// TestClassicDemandSync checks preview, a partial batch failure, and restart-safe resume.
func TestClassicDemandSync(t *testing.T) {
	e, source, immich := newFixture(t, "mirror")
	source.items = icloud.Snapshot{photo("old", "old.jpg")}
	runOK(t, e, false)
	source.items = nil
	var ids []string
	for n := range 27 {
		id := fmt.Sprintf("photo-%d", n)
		item := photo(id, id+".jpg")
		item.Media.URL = ""
		source.items = append(source.items, item)
		ids = append(ids, id)
	}
	var batches [][]string
	retryAt := time.Now().UTC().Add(12 * time.Minute).Truncate(time.Second)
	blocked := true
	source.resolve = func(_ context.Context, batch icloud.Snapshot) error {
		var requested []string
		for i := range batch {
			requested = append(requested, batch[i].ID)
			batch[i].Media.URL = "https://cvws.icloud-content.com/" + batch[i].Media.Filename
		}
		batches = append(batches, requested)
		if len(batches) == 2 && blocked {
			if len(immich.members) != 26 {
				t.Fatal("next batch was requested before the first was attached")
			}
			return &icloud.ThrottleError{Status: 509, RetryAt: retryAt}
		}
		return nil
	}
	if preview := runOK(t, e, true); preview.Planned != 27 || len(batches) != 0 {
		t.Fatalf("preview requested links or missed items: %+v", preview)
	}
	result, err := e.Run(t.Context(), "test", false)
	if !errors.Is(err, icloud.ErrThrottled) || len(result) != 1 || result[0].Uploaded != 25 || result[0].Detached != 0 ||
		result[0].RetryAt == nil || !result[0].RetryAt.Equal(retryAt) || !slices.Equal(batches[0], ids[:25]) || !slices.Equal(batches[1], ids[25:]) {
		t.Fatalf("unexpected partial sync: %+v, %v, %v", result, batches, err)
	}
	// Reopen the engine with the same persistent directory and the same remote fixtures.
	restarted := NewEngine(e.cfg, e.log)
	restarted.apple, restarted.source = e.apple, source
	page := httptest.NewRecorder()
	(&dashboard{engine: restarted, ctx: t.Context()}).handler().ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	if page.Code != 200 || !strings.Contains(page.Body.String(), "Next eligible retry") ||
		!strings.Contains(page.Body.String(), retryAt.Format("2006-01-02 15:04:05 UTC")) {
		t.Fatalf("dashboard did not show the saved cooldown: %d %s", page.Code, page.Body.String())
	}
	for _, attempt := range []struct {
		id      string
		preview bool
	}{{"test", true}, {"test", false}, {"", false}} {
		result, err := restarted.Run(t.Context(), attempt.id, attempt.preview)
		if err == nil || len(result) != 1 || result[0].RetryAt == nil || !result[0].RetryAt.Equal(retryAt) || len(batches) != 2 {
			t.Fatalf("attempt bypassed the cooldown: %+v %v", result, err)
		}
	}
	expireCooldown(t, e.cooldownPath(e.cfg.Albums[0].URL))
	blocked = false
	resumed := runOK(t, restarted, false)
	if resumed.Uploaded != 2 || resumed.Reused != 25 || resumed.Detached != 0 || len(batches) != 3 || !slices.Equal(batches[2], ids[25:]) {
		t.Fatalf("resume repeated requests or advanced removals early: %+v, %v", resumed, batches)
	}
	if repeated := runOK(t, restarted, false); repeated.Detached != 1 || len(batches) != 3 {
		t.Fatalf("unchanged run requested links or missed a confirmed removal: %+v, %v", repeated, batches)
	}
}

// TestPreviewCooldown checks operational backoff without creating any sync database.
func TestPreviewCooldown(t *testing.T) {
	e, source, _ := newFixture(t, "keep")
	source.err = &icloud.ThrottleError{Status: 509}
	path := e.cooldownPath(e.cfg.Albums[0].URL)
	for n, minimum := range []time.Duration{10 * time.Minute, 20 * time.Minute, 40 * time.Minute, time.Hour} {
		before := time.Now()
		result, err := e.Run(t.Context(), "test", true)
		if !errors.Is(err, icloud.ErrThrottled) || len(result) != 1 || result[0].RetryAt == nil || result[0].RetryAt.Sub(before) < minimum ||
			result[0].RetryAt.After(time.Now().Add(min(minimum+minimum/10, time.Hour))) {
			t.Fatalf("unexpected deadline for attempt %d: %+v %v", n, result, err)
		}
		expireCooldown(t, path)
	}
	if store, err := openState(t.Context(), e.cfg.DataDir, true); store.db != nil || err != nil {
		store.close()
		t.Fatalf("throttled Preview created sync state: %v", err)
	}
}
