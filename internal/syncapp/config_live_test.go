package syncapp

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jeeftor/icloudAlbums2Immich/internal/icloud"
)

const configLink = "https://www.icloud.com/sharedalbum/#B0123456789abc"
const replacementLink = "https://photos.icloud.com/shared/album/Q12345678901234567890"

// configuredDashboard starts with the same environment and missing file as Compose.
func configuredDashboard(t *testing.T) (*dashboard, string) {
	t.Helper()
	t.Setenv("IMMICH_URL", "https://immich.example.org")
	t.Setenv("IMMICH_API_KEY", "test-private-credential")
	t.Setenv("PUBLIC_ORIGIN", "https://dashboard.example.org")
	t.Setenv("DATA_DIR", filepath.Join(t.TempDir(), "state"))
	path := filepath.Join(t.TempDir(), "config.yml")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	engine, err := NewDashboardEngine(path, logger)
	if err != nil {
		t.Fatal(err)
	}
	return &dashboard{engine: engine, ctx: t.Context()}, path
}

// configRequest submits a browser form or JSON request to the actual HTTP routes.
func configRequest(h http.Handler, method, path, body, revision, origin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if revision != "" {
		r.Header.Set("If-Match", revision)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if body != "" {
		mediaType := "application/json"
		if path == "/config" {
			mediaType = "application/x-www-form-urlencoded"
		}
		r.Header.Set("Content-Type", mediaType)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// TestLiveConfiguration verifies the UI and REST operations share the mounted YAML.
func TestLiveConfiguration(t *testing.T) {
	d, path := configuredDashboard(t)
	h := d.handler()
	view, err := d.configView()
	if err != nil || !view.AlbumsEditable || len(view.Albums) != 0 {
		t.Fatalf("initial configuration: %+v, %v", view, err)
	}
	form := url.Values{"action": {"add"}, "revision": {view.Revision}, "name": {"Family"}, "mode": {"mirror"}, "url": {configLink}}
	if w := configRequest(h, "POST", "/config", form.Encode(), "", "https://other.example.org"); w.Code != 403 {
		t.Fatalf("cross-origin form: %d", w.Code)
	}
	if w := configRequest(h, "POST", "/config", form.Encode(), "", d.engine.cfg.PublicOrigin); w.Code != 303 {
		t.Fatalf("add from UI: %d %s", w.Code, w.Body)
	}
	page := configRequest(h, "GET", "/config", "", "", "")
	original := configRequest(h, "GET", "/api/config", "", "", "")
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "Family") ||
		!strings.Contains(page.Body.String(), "Classic iCloud · Mirror mode") ||
		!strings.Contains(page.Body.String(), `href="`+configLink+`" target="_blank" rel="noopener noreferrer"`) ||
		!strings.Contains(page.Body.String(), `<p class="share-link">`+configLink+`</p>`) ||
		bytes.Contains(page.Body.Bytes(), []byte("test-private-credential")) {
		t.Fatal("the configuration page must expose the saved gallery link without the API key")
	}
	if bytes.Contains(original.Body.Bytes(), []byte(configLink)) || bytes.Contains(original.Body.Bytes(), []byte("test-private-credential")) {
		t.Fatal("the configuration API exposed a share link or API key")
	}
	var saved configurationView
	if err := json.Unmarshal(original.Body.Bytes(), &saved); err != nil || len(saved.Albums) != 1 {
		t.Fatalf("read saved configuration: %v", err)
	}
	id := saved.Albums[0].ID
	pathAPI := "/api/albums/" + id
	if w := configRequest(h, "GET", pathAPI, "", "", ""); w.Code != 200 || strings.Contains(w.Body.String(), configLink) {
		t.Fatal("expected a redacted album response")
	}
	etag := original.Header().Get("ETag")
	if w := configRequest(h, "PATCH", pathAPI, `{"name":"Renamed"}`, "", ""); w.Code != 428 {
		t.Fatalf("missing revision: %d", w.Code)
	}
	if w := configRequest(h, "PATCH", pathAPI, `{"url":"https://example.org/"}`, etag, ""); w.Code != 422 {
		t.Fatalf("invalid URL saved: %d", w.Code)
	}
	changed := configRequest(h, "PATCH", pathAPI, `{"name":"Renamed","mode":"keep"}`, etag, "")
	if changed.Code != 200 || !strings.Contains(changed.Body.String(), id) {
		t.Fatalf("edit album: %d %s", changed.Code, changed.Body)
	}
	if w := configRequest(h, "DELETE", pathAPI, "", etag, ""); w.Code != 412 {
		t.Fatalf("stale delete: %d", w.Code)
	}
	loaded, err := LoadConfig(path)
	if err != nil || len(loaded.Albums) != 1 || loaded.Albums[0].ID != id || loaded.Albums[0].Name != "Renamed" {
		t.Fatalf("restart configuration: %v", err)
	}
	created := configRequest(h, "POST", "/api/albums", `{"name":"Other","url":"`+configLink+`"}`, changed.Header().Get("ETag"), "")
	if created.Code != 201 || created.Header().Get("Location") == "" {
		t.Fatalf("create from API: %d %s", created.Code, created.Body)
	}
	replacement := configRequest(h, "PATCH", pathAPI, `{"url":"`+replacementLink+`"}`, created.Header().Get("ETag"), "")
	if replacement.Code != 200 || strings.Contains(replacement.Body.String(), id) {
		t.Fatalf("replacement must use a new ID: %d %s", replacement.Code, replacement.Body)
	}
	removed := configRequest(h, "DELETE", created.Header().Get("Location"), "", replacement.Header().Get("ETag"), "")
	if removed.Code != 204 {
		t.Fatalf("remove from API: %d %s", removed.Code, removed.Body)
	}
	loaded, err = LoadConfig(path)
	if err != nil || len(loaded.Albums) != 1 || loaded.Albums[0].URL != replacementLink {
		t.Fatalf("remaining configuration: %v", err)
	}
}

// TestEnvironmentOwnsOverrides confirms the file is seeded once and shadowed without edits.
func TestEnvironmentOwnsOverrides(t *testing.T) {
	t.Setenv("SYNC_INTERVAL", "30m")
	t.Setenv("ALBUMS_JSON", `[{"id":"seeded","name":"From environment","url":"`+replacementLink+`"}]`)
	d, path := configuredDashboard(t)
	before, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(before, []byte("seeded")) || bytes.Contains(before, []byte("test-private-credential")) {
		t.Fatalf("bootstrap file: %v", err)
	}
	h := d.handler()
	if w := configRequest(h, "GET", "/config", "", "", ""); w.Code != 200 ||
		!strings.Contains(w.Body.String(), `href="`+replacementLink+`" target="_blank" rel="noopener noreferrer"`) ||
		!strings.Contains(w.Body.String(), `<p class="share-link">`+replacementLink+`</p>`) ||
		!strings.Contains(w.Body.String(), "CloudKit iCloud · Keep mode") ||
		!strings.Contains(w.Body.String(), `class="setting-tag source-environment">Environment`) ||
		!strings.Contains(w.Body.String(), `class="setting-tag setting-read-only">Read-only`) ||
		!strings.Contains(w.Body.String(), `class="setting-tag source-file">File`) ||
		!strings.Contains(w.Body.String(), `class="setting-tag setting-editable">Editable`) {
		t.Fatal("expected the gallery link, format, and setting badges for an environment-managed album")
	}
	etag := configRequest(h, "GET", "/api/config", "", "", "").Header().Get("ETag")
	if w := configRequest(h, "PATCH", "/api/albums/seeded", `{"name":"Ignored"}`, etag, ""); w.Code != 409 {
		t.Fatalf("environment-owned album edit: %d", w.Code)
	}
	if w := configRequest(h, "PATCH", "/api/config", `{"sync_interval":"1h"}`, etag, ""); w.Code != 409 {
		t.Fatalf("environment-owned interval edit: %d", w.Code)
	}
	t.Setenv("SYNC_INTERVAL", "10m")
	overlaid, err := d.configView()
	if err != nil || overlaid.Interval.Value != "10m0s" || overlaid.Interval.Editable {
		t.Fatalf("override view: %+v, %v", overlaid.Interval, err)
	}
	t.Setenv("SYNC_INTERVAL", "")
	if err := os.Unsetenv("ALBUMS_JSON"); err != nil {
		t.Fatal(err)
	}
	restored, err := d.configView()
	after, readErr := os.ReadFile(path)
	if err != nil || readErr != nil || !bytes.Equal(before, after) ||
		!restored.AlbumsEditable || restored.Interval.Value != "30m0s" || !restored.Interval.Editable {
		t.Fatalf("configuration failed to restore the saved value: %v", err)
	}
}

// TestImmichWebLink uses the saved destination and the effective browser URL.
func TestImmichWebLink(t *testing.T) {
	d, path := configuredDashboard(t)
	fixture, source, _ := newFixture(t, "keep")
	d.engine.remote, d.engine.source, d.engine.apple = fixture.remote, source, fixture.apple
	source.items = icloud.Snapshot{photo("fixture", "first.jpg")}
	h := d.handler()
	revision := configRequest(h, "GET", "/api/config", "", "", "").Header().Get("ETag")
	created := configRequest(h, "POST", "/api/albums", `{"name":"Family","url":"`+configLink+`"}`, revision, "")
	if created.Code != http.StatusCreated {
		t.Fatalf("create fixture album: %d", created.Code)
	}
	bad := configRequest(h, "PATCH", "/api/config", `{"immich_public_url":"https://user:secret@example.org"}`, created.Header().Get("ETag"), "")
	if bad.Code != http.StatusUnprocessableEntity {
		t.Fatalf("accepted a URL with credentials: %d", bad.Code)
	}
	form := url.Values{
		"action": {"immich_public_url"}, "revision": {strings.Trim(created.Header().Get("ETag"), `"`)},
		"immich_public_url": {"https://photos.example.org/immich/"},
	}
	if w := configRequest(h, "POST", "/config", form.Encode(), "", d.engine.cfg.PublicOrigin); w.Code != http.StatusSeeOther {
		t.Fatalf("save browser URL: %d %s", w.Code, w.Body)
	}
	current, err := LoadConfig(path)
	if err != nil || current.ImmichPublicURL != "https://photos.example.org/immich/" || current.ImmichURL != "https://immich.example.org" {
		t.Fatalf("the browser URL did not persist independently: %v", err)
	}
	page := configRequest(h, "GET", "/", "", "", "")
	if page.Code != http.StatusOK || strings.Contains(page.Body.String(), "Open in Immich") {
		t.Fatal("destination link appeared before the album ID was known")
	}
	if _, err := d.engine.Run(t.Context(), "", false); err != nil {
		t.Fatalf("sync fixture: %v", err)
	}
	page = configRequest(h, "GET", "/", "", "", "")
	if !strings.Contains(page.Body.String(), `href="https://photos.example.org/immich/albums/album"`) {
		t.Fatal("destination link did not use the saved browser URL and Immich ID")
	}
	t.Setenv("IMMICH_PUBLIC_URL", "https://override.example.org")
	read := configRequest(h, "GET", "/api/config", "", "", "")
	if w := configRequest(h, "PATCH", "/api/config", `{"immich_public_url":""}`, read.Header().Get("ETag"), ""); w.Code != http.StatusConflict {
		t.Fatalf("web URL is environment-owned: %d", w.Code)
	}
	if w := configRequest(h, "GET", "/", "", "", ""); !strings.Contains(w.Body.String(), `href="https://override.example.org/albums/album"`) {
		t.Fatal("destination link ignored the environment override")
	}
	t.Setenv("IMMICH_PUBLIC_URL", "")
	cleared := configRequest(h, "PATCH", "/api/config", `{"immich_public_url":""}`, read.Header().Get("ETag"), "")
	if cleared.Code != http.StatusOK {
		t.Fatalf("clear saved browser URL: %d %s", cleared.Code, cleared.Body)
	}
	if w := configRequest(h, "GET", "/", "", "", ""); strings.Contains(w.Body.String(), "Open in Immich") {
		t.Fatal("destination link remained after clearing the browser URL")
	}
}

// TestRunUsesSavedAlbums verifies that edits change the running engine's next preview.
func TestRunUsesSavedAlbums(t *testing.T) {
	d, _ := configuredDashboard(t)
	fixture, source, remote := newFixture(t, "keep")
	d.engine.remote, d.engine.source = fixture.remote, source
	source.items = icloud.Snapshot{photo("fixture", "first.jpg")}
	h := d.handler()
	revision := configRequest(h, "GET", "/api/config", "", "", "").Header().Get("ETag")
	created := configRequest(h, "POST", "/api/albums", `{"name":"Next run","url":"`+configLink+`"}`, revision, "")
	if created.Code != 201 {
		t.Fatalf("create: %d %s", created.Code, created.Body)
	}
	results, err := d.engine.Run(t.Context(), "", true)
	if err != nil || len(results) != 1 || results[0].Planned != 1 {
		t.Fatalf("next preview missed the saved album: %+v %v", results, err)
	}
	if w := configRequest(h, "DELETE", created.Header().Get("Location"), "", created.Header().Get("ETag"), ""); w.Code != 204 {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	results, err = d.engine.Run(t.Context(), "", false)
	if err != nil || len(results) != 0 || len(remote.events) != 0 {
		t.Fatalf("removed configuration caused remote changes: %+v %v", results, err)
	}
}

// TestAlbumPrefixRenamesExistingAlbum verifies live naming and environment precedence.
func TestAlbumPrefixRenamesExistingAlbum(t *testing.T) {
	d, path := configuredDashboard(t)
	fixture, source, remote := newFixture(t, "keep")
	d.engine.remote, d.engine.source, d.engine.apple = fixture.remote, source, fixture.apple
	source.items = icloud.Snapshot{photo("fixture", "first.jpg")}
	h := d.handler()
	revision := configRequest(h, "GET", "/api/config", "", "", "").Header().Get("ETag")
	created := configRequest(h, "POST", "/api/albums", `{"name":"Family","url":"`+configLink+`"}`, revision, "")
	if created.Code != 201 {
		t.Fatalf("create: %d %s", created.Code, created.Body)
	}
	if _, err := d.engine.Run(t.Context(), "", false); err != nil || remote.album.AlbumName != "[iCloud] Family" {
		t.Fatalf("default album name: %q, %v", remote.album.AlbumName, err)
	}
	saved := configRequest(h, "PATCH", "/api/config", `{"sync_interval":"30m","album_prefix":"  Shared  "}`, created.Header().Get("ETag"), "")
	if saved.Code != 200 {
		t.Fatalf("set prefix and interval: %d %s", saved.Code, saved.Body)
	}
	form := url.Values{"action": {"prefix"}, "revision": {strings.Trim(saved.Header().Get("ETag"), `"`)}, "album_prefix": {"Photos"}}
	if w := configRequest(h, "POST", "/config", form.Encode(), "", d.engine.cfg.PublicOrigin); w.Code != 303 {
		t.Fatalf("prefix form: %d %s", w.Code, w.Body)
	}
	current, err := LoadConfig(path)
	if err != nil || current.Interval != 30*time.Minute || current.albumPrefix() != "Photos" {
		t.Fatalf("saved settings: %v", err)
	}
	albumID := remote.album.ID
	if w := configRequest(h, "GET", "/", "", "", ""); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), "<strong>Photos Family</strong>") {
		t.Fatal("dashboard must show the planned destination before renaming")
	}
	events := len(remote.events)
	preview := configRequest(h, "POST", "/preview", "", "", d.engine.cfg.PublicOrigin)
	if preview.Code != 200 || !strings.Contains(preview.Body.String(), "Rename Immich album from [iCloud] Family to Photos Family") ||
		!strings.Contains(preview.Body.String(), "0 to upload or attach") {
		t.Fatalf("rename-only preview: %d %s", preview.Code, preview.Body)
	}
	if len(remote.events) != events || remote.album.AlbumName != "[iCloud] Family" {
		t.Fatal("preview changed the Immich album")
	}
	results, err := d.engine.Run(t.Context(), "", false)
	if err != nil || len(results) != 1 || results[0].Uploaded != 0 || results[0].Attached != 0 ||
		remote.album.ID != albumID || remote.album.AlbumName != "Photos Family" {
		t.Fatalf("rename changed identity or assets: %+v %v", results, err)
	}
	preview = configRequest(h, "POST", "/preview", "", "", d.engine.cfg.PublicOrigin)
	if preview.Code != 200 || strings.Contains(preview.Body.String(), "Rename Immich album") {
		t.Fatalf("unchanged name preview: %d %s", preview.Code, preview.Body)
	}
	t.Setenv("ALBUM_PREFIX", "")
	view, err := d.configView()
	if err != nil || view.AlbumPrefix.Editable || view.AlbumPrefix.Source != "environment" || view.AlbumPrefix.Value != "" {
		t.Fatalf("empty prefix override: %+v %v", view.AlbumPrefix, err)
	}
	if w := configRequest(h, "PATCH", "/api/config", `{"album_prefix":"Blocked"}`, strconv.Quote(view.Revision), ""); w.Code != 409 {
		t.Fatalf("editing an overridden prefix: %d", w.Code)
	}
	if w := configRequest(h, "GET", "/", "", "", ""); w.Code != http.StatusOK ||
		!strings.Contains(w.Body.String(), "<strong>Family</strong>") {
		t.Fatal("dashboard must show the planned destination without a prefix")
	}
	if _, err := d.engine.Run(t.Context(), "", false); err != nil || remote.album.AlbumName != "Family" || !remote.members["asset-1"] {
		t.Fatalf("cleared prefix should preserve membership: %q, %v", remote.album.AlbumName, err)
	}
}

// TestReadOnlyConfiguration verifies that an existing file mount can still be read.
func TestReadOnlyConfiguration(t *testing.T) {
	d, path := configuredDashboard(t)
	if err := os.Chmod(path, 0400); err != nil {
		t.Fatal(err)
	}
	if d.engine.live.writable() {
		t.Skip("runtime user can write read-only files")
	}
	h := d.handler()
	read := configRequest(h, "GET", "/api/config", "", "", "")
	if read.Code != 200 || !strings.Contains(read.Body.String(), `"albums_editable":false`) {
		t.Fatalf("read-only settings: %d %s", read.Code, read.Body)
	}
	write := configRequest(h, "POST", "/api/albums", `{"name":"Ignored","url":"`+configLink+`"}`, read.Header().Get("ETag"), "")
	if write.Code != 409 {
		t.Fatalf("read-only settings edit: %d", write.Code)
	}
}

// TestLiveIntervalStartsScheduler verifies that a saved setting can turn scheduling on.
func TestLiveIntervalStartsScheduler(t *testing.T) {
	t.Setenv("SYNC_INTERVAL", "0")
	d, _ := configuredDashboard(t)
	t.Setenv("SYNC_INTERVAL", "")
	stopped := make(chan struct{})
	go func() { d.schedule(0); close(stopped) }()
	t.Cleanup(func() { <-stopped })
	view, err := d.configView()
	if err != nil || !d.next.IsZero() {
		t.Fatalf("initial schedule: %+v, %v", view.Interval, err)
	}
	h := d.handler()
	etag := configRequest(h, "GET", "/api/config", "", "", "").Header().Get("ETag")
	if w := configRequest(h, "PATCH", "/api/config", `{"sync_interval":"1h"}`, etag, ""); w.Code != 200 {
		t.Fatalf("set interval: %d %s", w.Code, w.Body)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		d.mu.Lock()
		next := d.next
		d.mu.Unlock()
		if !next.IsZero() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("saved configuration did not reschedule the worker")
}
