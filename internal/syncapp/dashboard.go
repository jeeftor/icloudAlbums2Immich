package syncapp

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"sync"
	"time"
)

//go:embed dashboard.html
var dashboardHTML string

//go:embed favicon.png
var favicon []byte

var dashboardTemplate = template.Must(template.New("dashboard").Funcs(template.FuncMap{
	"when": func(t time.Time) string {
		if t.IsZero() {
			return "—"
		}
		return t.UTC().Format("2006-01-02 15:04:05 UTC")
	},
}).Parse(dashboardHTML))

type albumView struct {
	ID, Name, Mode string
	Latest         *Result
	History        []Result
}

type pageView struct {
	Albums  []albumView
	Preview []Result
	Next    time.Time
	Running bool
	Error   string
}

type dashboard struct {
	engine  *Engine
	ctx     context.Context
	mu      sync.Mutex
	next    time.Time
	working bool
	wg      sync.WaitGroup
}

// Serve initializes the status database and runs the dashboard and scheduler.
func (e *Engine) Serve(ctx context.Context) error {
	store, err := openState(ctx, e.cfg.DataDir, false)
	if err != nil {
		return err
	}
	store.close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	d := &dashboard{engine: e, ctx: ctx}
	if e.cfg.Interval > 0 {
		d.next = time.Now().Add(e.cfg.Interval)
		go d.schedule(e.cfg.Interval)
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
	e.log.Info("dashboard listening", "port", e.cfg.Port)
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
	if interval <= 0 {
		return
	}
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-d.ctx.Done():
			return
		case now := <-tick.C:
			d.mu.Lock()
			d.next = now.Add(interval)
			d.mu.Unlock()
			d.start("")
		}
	}
}

// start schedules a background sync if the worker is idle.
func (d *dashboard) start(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ctx.Err() != nil || !d.engine.mu.TryLock() {
		return false
	}
	d.working = true
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		_, err := d.engine.run(d.ctx, id, false)
		if err != nil && d.ctx.Err() == nil {
			d.engine.log.Error("sync failed", "error", err)
		}
		d.mu.Lock()
		d.working = false
		d.engine.mu.Unlock()
		d.mu.Unlock()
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
	mux.HandleFunc("POST /preview", func(w http.ResponseWriter, r *http.Request) { d.action(w, r, true) })
	mux.HandleFunc("POST /sync", func(w http.ResponseWriter, r *http.Request) { d.action(w, r, false) })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

// action validates the browser origin and runs a preview or queues a sync.
func (d *dashboard) action(w http.ResponseWriter, r *http.Request, preview bool) {
	origin := d.engine.cfg.PublicOrigin
	if origin == "" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		origin = scheme + "://" + r.Host
	}
	if len(r.Header.Values("Origin")) != 1 || !strings.EqualFold(r.Header.Get("Origin"), origin) {
		http.Error(w, "same-origin request required", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	id := r.PostForm.Get("album")
	valid := id == ""
	for _, a := range d.engine.cfg.Albums {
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
	results, err := d.engine.Run(r.Context(), id, true)
	switch {
	case errors.Is(err, errBusy):
		d.render(w, r, http.StatusConflict, nil, err.Error())
	case err != nil && len(results) == 0:
		d.render(w, r, http.StatusBadGateway, nil, err.Error())
	default:
		d.render(w, r, http.StatusOK, results, "")
	}
}

// render builds a fresh dashboard from persisted run history.
func (d *dashboard) render(w http.ResponseWriter, r *http.Request, status int, preview []Result, message string) {
	d.mu.Lock()
	page := pageView{Next: d.next, Running: d.working, Preview: preview, Error: message}
	d.mu.Unlock()
	s, err := openState(r.Context(), d.engine.cfg.DataDir, true)
	if err != nil {
		http.Error(w, "sync state unavailable", http.StatusInternalServerError)
		return
	}
	defer s.close()
	for _, a := range d.engine.cfg.Albums {
		view := albumView{ID: a.ID, Name: a.Name, Mode: a.Mode}
		view.History, err = s.history(r.Context(), a.ID)
		if err != nil {
			http.Error(w, "sync history unavailable", http.StatusInternalServerError)
			return
		}
		if len(view.History) > 0 {
			view.Latest = &view.History[0]
		}
		page.Albums = append(page.Albums, view)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if page.Running && r.Method == http.MethodGet {
		w.Header().Set("Refresh", "3")
	}
	w.WriteHeader(status)
	if err := dashboardTemplate.Execute(w, page); err != nil {
		d.engine.log.Error("dashboard render failed", "error", err)
	}
}
