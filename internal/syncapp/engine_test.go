package syncapp

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jeeftor/icloudAlbums2Immich/internal/icloud"
)

type fixtureSource struct {
	items   icloud.Snapshot
	resolve icloud.ResolveLinks
	err     error
}

func (s *fixtureSource) Inventory(context.Context, string) (icloud.Snapshot, icloud.ResolveLinks, error) {
	return s.items, s.resolve, s.err
}

type fixtureTransport func(*http.Request) (*http.Response, error)

func (f fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type fixtureImmich struct {
	album      remoteAlbum
	assets     map[string]asset
	checksums  map[string]string
	members    map[string]bool
	events     []string
	failAttach bool
	failUpload string
}

// newFixture uses the normal HTTP client and SQLite path with isolated remotes.
func newFixture(t *testing.T, mode string) (*Engine, *fixtureSource, *fixtureImmich) {
	t.Helper()
	f := &fixtureImmich{assets: make(map[string]asset), checksums: make(map[string]string), members: make(map[string]bool)}
	server := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(server.Close)
	cfg := Config{ImmichURL: server.URL, APIKey: "fixture", DataDir: filepath.Join(t.TempDir(), "state"), Albums: []Album{{ID: "test", Name: "Family", URL: "https://www.icloud.com/sharedalbum/#B0123456789abc", Mode: mode}}}
	e := NewEngine(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	source := &fixtureSource{}
	e.source = source
	e.apple.Transport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(r.URL.Path))}, nil
	})
	return e, source, f
}

// serve models the v3 endpoints that the engine may read or mutate.
func (f *fixtureImmich) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	send := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch r.Method + " " + r.URL.Path {
	case "GET /api/albums":
		albums := []remoteAlbum{}
		if f.album.ID != "" {
			albums = append(albums, f.album)
		}
		send(albums)
	case "GET /api/albums/album":
		send(f.album)
	case "POST /api/albums", "PATCH /api/albums/album":
		if json.NewDecoder(r.Body).Decode(&f.album) != nil {
			w.WriteHeader(400)
			return
		}
		f.album.ID = "album"
		f.events = append(f.events, "album")
		send(f.album)
	case "POST /api/search/metadata":
		var req struct {
			Filter struct{ AlbumIDs struct{ Any []string } }
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || !slices.Equal(req.Filter.AlbumIDs.Any, []string{"album"}) {
			w.WriteHeader(400)
			return
		}
		list := []asset{}
		for id := range f.members {
			list = append(list, asset{ID: id})
		}
		send(map[string]any{"assets": map[string]any{"items": list, "nextCursor": nil}})
	case "POST /api/assets/bulk-upload-check":
		var req struct {
			Assets []struct{ ID, Checksum string }
		}
		if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Assets) != 1 {
			w.WriteHeader(400)
			return
		}
		check := req.Assets[0]
		result := map[string]any{"id": check.ID, "action": "accept"}
		if id := f.checksums[check.Checksum]; id != "" {
			result["action"], result["reason"], result["assetId"] = "reject", "duplicate", id
		}
		send(map[string]any{"results": []any{result}})
	case "POST /api/assets":
		if r.ParseMultipartForm(1<<20) != nil {
			w.WriteHeader(400)
			return
		}
		file, header, err := r.FormFile("assetData")
		if err != nil {
			w.WriteHeader(400)
			return
		}
		defer file.Close()
		if f.failUpload == header.Filename {
			w.WriteHeader(503)
			return
		}
		data, _ := io.ReadAll(file)
		sum := sha1.Sum(data)
		checksum := hex.EncodeToString(sum[:])
		id := fmt.Sprintf("asset-%d", len(f.assets)+1)
		f.checksums[checksum] = id
		kind := "IMAGE"
		if strings.HasSuffix(header.Filename, ".mov") {
			kind = "VIDEO"
		}
		motion := r.FormValue("livePhotoVideoId")
		if motion != "" && f.assets[motion].Type != "VIDEO" {
			w.WriteHeader(400)
			return
		}
		f.assets[id] = asset{ID: id, Type: kind, LivePhotoVideoID: motion, Visibility: r.FormValue("visibility")}
		f.events = append(f.events, "upload "+header.Filename+" "+motion)
		send(map[string]string{"id": id, "status": "created"})
	case "PUT /api/albums/album/assets", "DELETE /api/albums/album/assets":
		var req struct{ IDs []string }
		if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.IDs) != 1 {
			w.WriteHeader(400)
			return
		}
		id := req.IDs[0]
		if r.Method == "PUT" {
			if f.failAttach {
				w.WriteHeader(503)
				return
			}
			f.events = append(f.events, "attach "+id)
			f.members[id] = true
		} else {
			f.events = append(f.events, "detach "+id)
			delete(f.members, id)
		}
		send([]map[string]any{{"id": id, "success": true}})
	default:
		id := strings.TrimPrefix(r.URL.Path, "/api/assets/")
		if a, found := f.assets[id]; r.Method == "GET" && found {
			send(a)
			return
		}
		w.WriteHeader(404)
	}
}

func photo(id, filename string) icloud.Item {
	return icloud.Item{ID: id, Media: icloud.Resource{URL: "https://cvws.icloud-content.com/" + filename, Fingerprint: filename, Filename: filename}}
}

func runOK(t *testing.T, e *Engine, preview bool) Result {
	t.Helper()
	got, err := e.Run(t.Context(), "test", preview)
	if err != nil || len(got) != 1 {
		t.Fatalf("run: %+v, %v", got, err)
	}
	return got[0]
}

// TestImmichBacklink covers new and existing albums without replacing notes or assets.
func TestImmichBacklink(t *testing.T) {
	e, source, remote := newFixture(t, "keep")
	source.items = icloud.Snapshot{photo("one", "one.jpg")}
	e.cfg.PublicOrigin = "https://sync.example.org"
	const firstLink = "https://sync.example.org/#album-test"
	const firstLine = "Sync dashboard: " + firstLink
	if result := runOK(t, e, false); result.Attached != 1 || !strings.Contains(remote.album.Description, firstLine) {
		t.Fatalf("initial sync did not create the backlink: %+v, %q", result, remote.album.Description)
	}
	legacy := "My notes.\nSync dashboard: see the guide.\n\n" + strings.TrimSuffix(remote.album.Description, "\n"+firstLine)
	remote.album.Description, remote.events = legacy, nil
	if preview := runOK(t, e, true); preview.AlbumBacklink == nil || preview.AlbumBacklink.URL != firstLink || len(remote.events) != 0 {
		t.Fatalf("preview did not report the read-only backlink plan: %+v, %v", preview, remote.events)
	}
	if result := runOK(t, e, false); result.Uploaded != 0 || result.Reused != 1 ||
		remote.album.Description != legacy+"\n"+firstLine || !slices.Equal(remote.events, []string{"album"}) {
		t.Fatalf("sync did not patch only the existing album: %+v, %q, %v", result, remote.album.Description, remote.events)
	}
	remote.events = nil
	runOK(t, e, false)
	if len(remote.events) != 0 {
		t.Fatalf("unchanged backlink caused another write: %v", remote.events)
	}
	e.cfg.PublicOrigin = "https://new-sync.example.org"
	runOK(t, e, false)
	if remote.album.Description != legacy+"\nSync dashboard: https://new-sync.example.org/#album-test" {
		t.Fatalf("changing the origin did not replace the managed line: %q", remote.album.Description)
	}
	e.cfg.PublicOrigin = ""
	e.cfg.Albums[0].Name = "New name"
	if preview := runOK(t, e, true); preview.AlbumBacklink == nil || preview.AlbumBacklink.URL != "" {
		t.Fatalf("preview did not report removing the backlink: %+v", preview)
	}
	if result := runOK(t, e, false); result.Uploaded != 0 || remote.album.ID != "album" ||
		remote.album.AlbumName != "[iCloud] New name" || remote.album.Description != legacy || len(remote.members) != 1 {
		t.Fatalf("clearing the link or renaming changed unrelated fields: %+v, %+v", result, remote.album)
	}
}

// TestReconciliation verifies update order, retained assets, and membership repair.
func TestReconciliation(t *testing.T) {
	for _, mode := range []string{"keep", "mirror"} {
		t.Run(mode, func(t *testing.T) {
			e, s, f := newFixture(t, mode)
			downloads := 0
			transport := e.apple.Transport
			e.apple.Transport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
				downloads++
				return transport.RoundTrip(r)
			})
			s.items = icloud.Snapshot{photo("one", "one.jpg"), photo("two", "two.jpg"), photo("shared", "two.jpg")}
			r := runOK(t, e, true)
			if r.Planned != 3 || len(f.events) != 0 {
				t.Fatal("preview attempted writes")
			}
			if _, err := os.Stat(e.cfg.DataDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("preview changed local state")
			}
			r = runOK(t, e, false)
			if r.Uploaded != 2 || r.Attached != 2 || downloads != 2 || f.album.AlbumName != "[iCloud] Family" {
				t.Fatalf("first sync: %+v", r)
			}
			f.members["manual"] = true
			delete(f.members, "asset-1")
			s.items[0].Created = time.Unix(1234, 0)
			r = runOK(t, e, false)
			if r.Uploaded != 0 || r.Attached != 1 || downloads != 2 {
				t.Fatalf("repeat repair: %+v", r)
			}
			s.items[0] = photo("one", "edited.jpg")
			r = runOK(t, e, false)
			if r.Uploaded != 1 || r.Detached != 1 || !slices.Equal(f.events[len(f.events)-2:], []string{"attach asset-3", "detach asset-1"}) {
				t.Fatalf("replacement order: %v", f.events)
			}
			s.items = icloud.Snapshot{s.items[0], s.items[2]}
			runOK(t, e, false)
			runOK(t, e, false)
			if !f.members["asset-2"] {
				t.Fatal("removed a shared source membership")
			}
			s.items = s.items[:1]
			runOK(t, e, true)
			runOK(t, e, true)
			if runOK(t, e, false).Detached != 0 {
				t.Fatal("preview advanced removal counter")
			}
			s.err = errors.New("incomplete source")
			if _, err := e.Run(t.Context(), "test", false); err == nil || !f.members["asset-2"] {
				t.Fatal("source failure authorized detachment")
			}
			s.err = nil
			r = runOK(t, e, false)
			if (r.Detached == 1) != (mode == "mirror") || !f.members["manual"] || len(f.assets) != 3 {
				t.Fatalf("unexpected removal outcome: %+v", r)
			}
		})
	}
}

// TestSourceReplacementCannotMirrorPreviousAlbum prevents the old ID from crossing sources.
func TestSourceReplacementCannotMirrorPreviousAlbum(t *testing.T) {
	e, source, remote := newFixture(t, "mirror")
	source.items = icloud.Snapshot{photo("one", "one.jpg")}
	runOK(t, e, false)
	e.cfg.Albums[0].URL = replacementLink
	source.items = nil
	before := len(remote.events)
	if _, err := e.Run(t.Context(), "test", false); err == nil || !strings.Contains(err.Error(), "new ID") {
		t.Fatalf("replacement should require an independent state ID: %v", err)
	}
	if len(remote.events) != before || !remote.members["asset-1"] {
		t.Fatal("replacement changed the previous Immich album")
	}
}

// TestLivePhotoResume verifies motion-first uploads and durable retry checkpoints.
func TestLivePhotoResume(t *testing.T) {
	e, s, f := newFixture(t, "keep")
	live := photo("live", "still.jpg")
	live.Live = true
	motion := photo("motion", "motion.mov").Media
	live.Motion = &motion
	movie := photo("movie", "movie.mov")
	movie.Video = true
	s.items = icloud.Snapshot{live, movie}
	f.failUpload = "still.jpg"
	if _, err := e.Run(t.Context(), "test", false); err == nil {
		t.Fatal("expected failed still")
	}
	f.failUpload = ""
	f.failAttach = true
	if _, err := e.Run(t.Context(), "test", false); err == nil {
		t.Fatal("expected failed attach")
	}
	f.failAttach = false
	r := runOK(t, e, false)
	if r.Uploaded != 0 || r.LivePhotos != 1 || r.Videos != 1 || f.assets["asset-3"].LivePhotoVideoID != "asset-1" ||
		!f.members["asset-3"] || !f.members["asset-2"] || f.members["asset-1"] {
		t.Fatalf("unexpected retry state: %+v %v", r, f.events)
	}
}

// TestAppleDownloadThrottling verifies that a partial sync resumes without downloading completed items.
func TestAppleDownloadThrottling(t *testing.T) {
	e, source, immich := newFixture(t, "mirror")
	source.items = icloud.Snapshot{photo("one", "one.jpg"), photo("two", "two.jpg"), photo("three", "three.jpg")}
	var downloads []string
	throttle := true
	e.apple.Transport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		downloads = append(downloads, r.URL.Path)
		status := http.StatusOK
		if throttle && r.URL.Path == "/two.jpg" {
			status = 509
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(r.URL.Path))}, nil
	})
	result, err := e.Run(t.Context(), "test", false)
	if !errors.Is(err, icloud.ErrThrottled) || !slices.Equal(downloads, []string{"/one.jpg", "/two.jpg"}) ||
		len(result) != 1 || result[0].Uploaded != 1 || result[0].Detached != 0 || len(immich.members) != 1 || result[0].RetryAt == nil {
		t.Fatalf("partial sync lost progress or continued past throttling: downloads=%v result=%+v err=%v", downloads, result, err)
	}
	expireCooldown(t, e.cooldownPath(e.cfg.Albums[0].URL))
	throttle, downloads = false, nil
	result, err = e.Run(t.Context(), "test", false)
	if err != nil || len(result) != 1 || result[0].Reused != 1 || len(immich.members) != 3 ||
		!slices.Equal(downloads, []string{"/two.jpg", "/three.jpg"}) {
		t.Fatalf("sync did not resume: downloads=%v result=%+v err=%v", downloads, result, err)
	}
}

// TestDuplicateLinkPreserved checks that a checksum match with another link is reported.
func TestDuplicateLinkPreserved(t *testing.T) {
	e, s, f := newFixture(t, "keep")
	live := photo("live", "still.jpg")
	live.Live = true
	motion := photo("motion", "motion.mov").Media
	live.Motion = &motion
	s.items = icloud.Snapshot{live}
	sum := sha1.Sum([]byte("/still.jpg"))
	f.checksums[hex.EncodeToString(sum[:])] = "existing"
	f.assets["existing"] = asset{ID: "existing", Type: "IMAGE", LivePhotoVideoID: "other-motion"}
	results, err := e.Run(t.Context(), "test", false)
	if err == nil || len(results) != 1 || !strings.Contains(strings.Join(results[0].Warnings, " "), "incompatible duplicate") ||
		f.assets["existing"].LivePhotoVideoID != "other-motion" || f.members["existing"] {
		t.Fatalf("unexpected duplicate handling: %+v %v", results, err)
	}
}

// TestDashboardActions verifies request origin, methods, preview, and queued sync.
func TestDashboardActions(t *testing.T) {
	e, s, f := newFixture(t, "keep")
	s.items = icloud.Snapshot{photo("one", "one.jpg")}
	e.cfg.PublicOrigin = "https://dashboard.example.org"
	d := &dashboard{engine: e, ctx: t.Context()}
	h := d.handler()
	action := func(method, path, origin string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(url.Values{"album": {"test"}}.Encode()))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	if code := action("GET", "/sync", "").Code; code != 405 {
		t.Fatalf("GET /sync: %d", code)
	}
	if code := action("POST", "/sync", "https://other.example.org").Code; code != 403 {
		t.Fatalf("cross-origin: %d", code)
	}
	if w := action("GET", "/", ""); w.Code != 200 ||
		!strings.Contains(w.Body.String(), "Classic iCloud · Keep mode") ||
		!strings.Contains(w.Body.String(), "<strong>[iCloud] Family</strong>") ||
		!strings.Contains(w.Body.String(), `href="`+e.cfg.Albums[0].URL+`" target="_blank" rel="noopener noreferrer"`) {
		t.Fatal("dashboard did not link to the iCloud gallery with referrer privacy")
	}
	if w := action("POST", "/preview", e.cfg.PublicOrigin); w.Code != 200 || !strings.Contains(w.Body.String(), "1 to upload or attach") {
		t.Fatalf("preview: %d", w.Code)
	}
	if len(f.events) != 0 {
		t.Fatal("dashboard preview mutated Immich")
	}
	s.err = errors.New("Apple returned HTTP 509")
	if w := action("POST", "/preview", e.cfg.PublicOrigin); w.Code != 200 ||
		!strings.Contains(w.Body.String(), "HTTP 509") ||
		!strings.Contains(w.Body.String(), "Counts and planned changes unavailable") ||
		strings.Contains(w.Body.String(), "0 to upload or attach") {
		t.Fatalf("failed preview did not distinguish missing counts: %d", w.Code)
	}
	s.err = nil
	if code := action("POST", "/sync", e.cfg.PublicOrigin).Code; code != 303 {
		t.Fatalf("sync: %d", code)
	}
	d.wg.Wait()
	if w := action("GET", "/", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "1 uploaded") {
		t.Fatalf("history: %d %s", w.Code, w.Body.String())
	}
}

// TestDashboardInventory separates verified counts from a previously failed sync.
func TestDashboardInventory(t *testing.T) {
	e, source, _ := newFixture(t, "keep")
	ctx := t.Context()
	old := time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC)
	store, err := openState(ctx, e.cfg.DataDir, false)
	if err != nil {
		t.Fatal(err)
	}
	const failure = "read iCloud album: Apple returned HTTP 509"
	err = store.record(ctx, Result{AlbumID: "test", Started: old, Finished: old.Add(time.Second), Error: failure})
	store.close()
	if err != nil {
		t.Fatal(err)
	}
	handler := (&dashboard{engine: e, ctx: ctx}).handler()
	request := func(method, path string) string {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "http://dashboard.example.org"+path, strings.NewReader("album=test"))
		r.Header.Set("Origin", "http://dashboard.example.org")
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s returned %d", method, path, w.Code)
		}
		return w.Body.String()
	}
	page := request(http.MethodGet, "/")
	if !strings.Contains(page, "iCloud inventory unavailable") || strings.Contains(page, `<dl class="metrics">`) {
		t.Fatal("failed legacy run was rendered as a measured empty inventory")
	}
	source.items = icloud.Snapshot{photo("one", "one.jpg"), photo("two", "two.jpg"), photo("three", "three.jpg")}
	page = request(http.MethodPost, "/preview")
	for _, expected := range []string{"Last sync failed", failure, "iCloud inventory · Previewed", "3 to upload or attach", "<dd>3</dd><dt>Photos</dt>"} {
		if !strings.Contains(page, expected) {
			t.Fatalf("preview response missing %q", expected)
		}
	}
	if logs := request(http.MethodGet, "/logs"); !strings.Contains(logs, failure) || strings.Count(logs, `<article class="panel">`) != 1 {
		t.Fatal("preview changed the saved sync history")
	}
	source.items = icloud.Snapshot{}
	runOK(t, e, false)
	page = request(http.MethodGet, "/")
	if !strings.Contains(page, "iCloud inventory · From sync ending") || !strings.Contains(page, "<dd>0</dd><dt>Photos</dt>") {
		t.Fatal("verified empty inventory did not display its counts")
	}
}

// TestDashboardFavicon verifies that browsers can fetch the advertised icon.
func TestDashboardFavicon(t *testing.T) {
	e, _, _ := newFixture(t, "keep")
	h := (&dashboard{engine: e, ctx: t.Context()}).handler()
	page := httptest.NewRecorder()
	h.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), `href="/favicon.png"`) {
		t.Fatal("dashboard did not advertise the favicon")
	}
	icon := httptest.NewRecorder()
	h.ServeHTTP(icon, httptest.NewRequest(http.MethodGet, "/favicon.png", nil))
	if icon.Code != http.StatusOK || icon.Header().Get("Content-Type") != "image/png" {
		t.Fatal("favicon response did not contain a PNG")
	}
	img, err := png.Decode(icon.Body)
	if err != nil {
		t.Fatalf("decode favicon: %v", err)
	}
	if img.Bounds().Dx() != 32 || img.Bounds().Dy() != 32 {
		t.Fatalf("unexpected favicon dimensions: %v", img.Bounds())
	}
}

// TestBrowserAssets verifies the version footer and same-origin web assets.
func TestBrowserAssets(t *testing.T) {
	d, path := configuredDashboard(t)
	if err := os.WriteFile(path, []byte("albums: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	d.version = "v0.0.0-test"
	handler := d.handler()
	for _, path := range []string{"/", "/config"} {
		w := configRequest(handler, http.MethodGet, path, "", "", "")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `href="/web.css"`) ||
			!strings.Contains(w.Body.String(), "Version <span>v0.0.0-test</span>") ||
			!strings.Contains(w.Header().Get("Content-Security-Policy"), "style-src 'self'") {
			t.Fatalf("%s did not advertise the version and same-origin stylesheet", path)
		}
	}
	if w := configRequest(handler, http.MethodGet, "/config", "", "", ""); !strings.Contains(w.Body.String(), `class="setting-tag">Default`) {
		t.Fatal("effective configuration must label settings with default values")
	}
	w := configRequest(handler, http.MethodGet, "/web.css", "", "", "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/css; charset=utf-8" || w.Body.Len() == 0 {
		t.Fatal("stylesheet did not return CSS")
	}
	w = configRequest(handler, http.MethodGet, "/web.js", "", "", "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/javascript; charset=utf-8" || w.Body.Len() == 0 {
		t.Fatal("preview interaction did not return JavaScript")
	}
}

// TestSchedule uses the same worker slot while an automatic run is active.
func TestSchedule(t *testing.T) {
	e, _, _ := newFixture(t, "keep")
	source := &blockingSource{started: make(chan struct{}), release: make(chan struct{})}
	e.source = source
	ctx, cancel := context.WithCancel(t.Context())
	d := &dashboard{engine: e, ctx: ctx}
	defer func() { cancel(); d.mu.Lock(); d.mu.Unlock(); d.wg.Wait() }()
	d.schedule(0)
	if source.calls.Load() != 0 {
		t.Fatal("zero interval started work")
	}
	go d.schedule(5 * time.Millisecond)
	select {
	case <-source.started:
	case <-time.After(time.Second):
		t.Fatal("automatic run did not start")
	}
	if d.start("test") {
		t.Fatal("manual request overlapped scheduled work")
	}
	if _, err := e.Run(t.Context(), "test", true); !errors.Is(err, errBusy) {
		t.Fatal("preview overlapped scheduled work")
	}
}

type blockingSource struct {
	calls   atomic.Int32
	started chan struct{}
	release chan struct{}
}

func (s *blockingSource) Inventory(ctx context.Context, _ string) (icloud.Snapshot, icloud.ResolveLinks, error) {
	if s.calls.Add(1) == 1 {
		close(s.started)
	}
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case <-s.release:
		return icloud.Snapshot{}, nil, nil
	}
}
