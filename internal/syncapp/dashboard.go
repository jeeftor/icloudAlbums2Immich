package syncapp

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jeeftor/icloudAlbums2Immich/internal/icloud"
)

//go:embed dashboard.html
var dashboardHTML string

//go:embed favicon.png
var favicon []byte

//go:embed web.css
var webCSS string

//go:embed web.js
var webJS string

var pageFunctions = template.FuncMap{
	"when": func(t time.Time) string {
		if t.IsZero() {
			return "—"
		}
		return t.UTC().Format("2006-01-02 15:04:05 UTC")
	},
	"duration": func(start, end time.Time) string {
		if start.IsZero() || end.Before(start) {
			return "—"
		}
		return end.Sub(start).Round(time.Second).String()
	},
}

var dashboardTemplate = template.Must(template.New("dashboard").Funcs(pageFunctions).Parse(dashboardHTML))

type inventoryView struct {
	Result
	FromPreview bool
}

// albumDashboardPath points to an album card or the dashboard itself.
func albumDashboardPath(id string) string {
	if id == "" {
		return "/"
	}
	return "/#album-" + id
}

type albumView struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Mode       string         `json:"mode"`
	Latest     *Result        `json:"latest,omitempty"`
	History    []Result       `json:"history,omitempty"`
	RetryAt    *time.Time     `json:"retry_at,omitempty"`
	SourceURL  string         `json:"-"`
	SourceKind string         `json:"-"`
	TargetName string         `json:"-"`
	ImmichLink string         `json:"-"`
	Inventory  *inventoryView `json:"-"`
}

// viewAlbum projects a validated album for the browser and redacted APIs.
func viewAlbum(a Album, prefix string) albumView {
	format, _, _ := icloud.ParseLink(a.URL)
	if format == "Shared Streams" {
		format = "Classic"
	}
	return albumView{ID: a.ID, Name: a.Name, Mode: a.Mode, SourceURL: a.URL,
		SourceKind: format, TargetName: a.immichName(prefix)}
}

type pageView struct {
	Albums  []albumView
	Preview []Result
	Next    time.Time
	Active  *runActivity
	Error   string
	Version string
}

type dashboard struct {
	engine  *Engine
	ctx     context.Context
	version string
	mu      sync.Mutex
	next    time.Time
	active  *runActivity
	wg      sync.WaitGroup
}

// Serve initializes the status database and runs the dashboard and scheduler.
func (e *Engine) Serve(ctx context.Context, version string) error {
	store, err := openState(ctx, e.cfg.DataDir, false)
	if err != nil {
		return err
	}
	store.close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	d := &dashboard{engine: e, ctx: ctx, version: version}
	if e.cfg.Interval > 0 {
		d.next = time.Now().Add(e.cfg.Interval)
	}
	server := &http.Server{
		Addr: fmt.Sprintf(":%d", e.cfg.Port), Handler: d.handler(),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, IdleTimeout: time.Minute,
	}
	stop := context.AfterFunc(ctx, func() {
		shutdown, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		_ = server.Shutdown(shutdown)
	})
	e.log.Info("dashboard listening", "version", version, "port", e.cfg.Port)
	if e.cfg.Interval > 0 || e.live != nil {
		go d.schedule(e.cfg.Interval)
	}
	err = server.ListenAndServe()
	cancel()
	stop()
	d.mu.Lock()
	d.mu.Unlock()
	d.wg.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// schedule offers automatic work to the same slot as interactive work.
func (d *dashboard) schedule(interval time.Duration) {
	var changes <-chan time.Duration
	if d.engine.live != nil {
		changes = d.engine.live.changed
	}
	for interval > 0 || changes != nil {
		interval = d.waitForSchedule(interval, changes)
		if d.ctx.Err() != nil {
			return
		}
	}
}

// waitForSchedule applies interval updates and hands scheduled work to the worker.
func (d *dashboard) waitForSchedule(interval time.Duration, changes <-chan time.Duration) time.Duration {
	var ticks <-chan time.Time
	if interval > 0 {
		tick := time.NewTicker(interval)
		defer tick.Stop()
		ticks = tick.C
	}
	for {
		select {
		case <-d.ctx.Done():
			return 0
		case next := <-changes:
			d.mu.Lock()
			d.next = time.Time{}
			if next > 0 {
				d.next = time.Now().Add(next)
			}
			d.mu.Unlock()
			return next
		case now := <-ticks:
			d.mu.Lock()
			d.next = now.Add(interval)
			d.mu.Unlock()
			d.start("")
		}
	}
}

// start schedules a background sync if the worker is idle.
func (d *dashboard) start(id string) bool {
	run, ctx := d.beginActivity(d.ctx, id, false)
	if run == nil {
		return false
	}
	go func() {
		defer d.finishActivity(run)
		results, err := d.runActivity(ctx, run)
		if errors.Is(context.Cause(ctx), errSyncStopped) {
			if !slices.ContainsFunc(results, func(r Result) bool { return r.Stopped }) {
				d.recordRunOutcome(ctx, Result{AlbumID: id, Started: run.Started, Finished: time.Now(), Stopped: true})
			}
			d.engine.log.Info("sync stopped", "album", id)
		} else if err != nil && d.ctx.Err() == nil {
			if len(results) == 0 {
				d.recordRunOutcome(ctx, Result{AlbumID: id, Started: run.Started, Finished: time.Now(), Error: err.Error()})
			}
			d.engine.log.Error("sync failed", "error", err)
		}
	}()
	return true
}

// handler serves status and registers method-specific action routes.
func (d *dashboard) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { d.render(w, r, 200, nil, "") })
	mux.HandleFunc("GET /favicon.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(favicon)
	})
	mux.HandleFunc("GET /web.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = w.Write([]byte(webCSS))
	})
	mux.HandleFunc("GET /web.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write([]byte(webJS))
	})
	mux.HandleFunc("POST /preview", func(w http.ResponseWriter, r *http.Request) { d.action(w, r, true) })
	mux.HandleFunc("POST /sync", func(w http.ResponseWriter, r *http.Request) { d.action(w, r, false) })
	mux.HandleFunc("POST /stop", d.stopSync)
	mux.HandleFunc("GET /api/run", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, d.activitySnapshot())
	})
	mux.HandleFunc("GET /logs", d.renderLogs)
	d.configRoutes(mux)
	if d.engine.cfg.MCPToken != "" || d.engine.cfg.MCPAllowUnauthenticated {
		mux.Handle("/mcp", d.mcpHandler())
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'; style-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

// action validates the browser origin and runs a preview or queues a sync.
func (d *dashboard) action(w http.ResponseWriter, r *http.Request, preview bool) {
	if !d.validOrigin(r, true) {
		http.Error(w, "same-origin request required", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	id := r.PostForm.Get("album")
	snapshot, err := d.engine.configuration()
	if err != nil {
		d.render(w, r, http.StatusServiceUnavailable, nil, err.Error())
		return
	}
	valid := id == ""
	for _, a := range snapshot.config.Albums {
		valid = valid || a.ID == id
	}
	if !valid {
		http.Error(w, "unknown album", http.StatusNotFound)
		return
	}
	if !preview {
		if !d.start(id) {
			d.render(w, r, http.StatusConflict, nil, errBusy.Error())
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	results, err := d.preview(r.Context(), id)
	switch {
	case errors.Is(err, errBusy):
		d.render(w, r, http.StatusConflict, nil, err.Error())
	case err != nil && len(results) == 0:
		d.render(w, r, http.StatusBadGateway, nil, err.Error())
	default:
		d.render(w, r, http.StatusOK, results, "")
	}
}

// validOrigin checks browser-origin requests against the configured public origin.
func (d *dashboard) validOrigin(r *http.Request, required bool) bool {
	origin := d.engine.cfg.PublicOrigin
	if origin == "" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		origin = scheme + "://" + r.Host
	}
	values := r.Header.Values("Origin")
	if len(values) == 0 {
		return !required
	}
	return len(values) == 1 && strings.EqualFold(values[0], origin)
}

// render builds a fresh dashboard from persisted run history.
func (d *dashboard) render(w http.ResponseWriter, r *http.Request, status int, preview []Result, message string) {
	d.mu.Lock()
	page := pageView{Next: d.next, Preview: preview, Error: message, Version: d.version}
	d.mu.Unlock()
	page.Active = d.activitySnapshot()
	var err error
	page.Albums, err = d.albumStatus(r.Context())
	if err != nil {
		page.Error = err.Error()
		status = http.StatusServiceUnavailable
	}
	for _, result := range preview {
		if !result.InventoryRead {
			continue
		}
		for i := range page.Albums {
			album := &page.Albums[i]
			if album.ID == result.AlbumID && (album.Inventory == nil || !result.Finished.Before(album.Inventory.Finished)) {
				album.Inventory = &inventoryView{Result: result, FromPreview: true}
				break
			}
		}
	}
	if page.Active != nil && page.Active.Scope != "" && !slices.ContainsFunc(page.Albums, func(a albumView) bool {
		return a.ID == page.Active.Scope
	}) {
		page.Active.Scope = ""
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := dashboardTemplate.Execute(w, page); err != nil {
		d.engine.log.Error("dashboard render failed", "error", err)
	}
}

// albumStatus joins the current list with existing, read-only sync history.
func (d *dashboard) albumStatus(ctx context.Context) ([]albumView, error) {
	snapshot, err := d.engine.configuration()
	if err != nil {
		return nil, err
	}
	s, err := openState(ctx, d.engine.cfg.DataDir, true)
	if err != nil {
		return nil, err
	}
	defer s.close()
	list := make([]albumView, 0, len(snapshot.config.Albums))
	prefix := snapshot.config.albumPrefix()
	for _, a := range snapshot.config.Albums {
		view := viewAlbum(a, prefix)
		cooldown, err := readCooldown(d.engine.cooldownPath(a.URL))
		if err != nil {
			return nil, err
		}
		if cooldown.Until.After(time.Now()) {
			view.RetryAt = &cooldown.Until
		}
		if webURL := snapshot.config.ImmichPublicURL; webURL != "" {
			state, err := s.load(ctx, a.ID)
			if err != nil {
				return nil, err
			}
			if state.RemoteID != "" && (state.SourceIdentity == "" || state.SourceIdentity == sourceIdentity(a.URL)) {
				view.ImmichLink, _ = url.JoinPath(webURL, "albums", url.PathEscape(state.RemoteID))
			}
		}
		view.History, err = s.history(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		if len(view.History) > 0 {
			view.Latest = &view.History[0]
		}
		for _, result := range view.History {
			if result.inventoryAvailable() {
				view.Inventory = &inventoryView{Result: result}
				break
			}
		}
		list = append(list, view)
	}
	return list, nil
}
