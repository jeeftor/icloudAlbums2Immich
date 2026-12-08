package syncapp

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"time"
)

var errSyncStopped = errors.New("sync stopped by user")

type runUpdate struct {
	Album   string `json:"album"`
	Stage   string `json:"stage"`
	Done    int    `json:"done"`
	Total   int    `json:"total"`
	Percent *int   `json:"percent,omitempty"`
}

type runActivity struct {
	runUpdate
	ID       string    `json:"id"`
	Scope    string    `json:"scope"`
	Started  time.Time `json:"started"`
	Preview  bool      `json:"preview"`
	Stopping bool      `json:"stopping"`
	cancel   context.CancelCauseFunc
}

// beginActivity reserves the existing worker slot before exposing progress.
func (d *dashboard) beginActivity(parent context.Context, id string, preview bool) (*runActivity, context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ctx.Err() != nil || !d.engine.mu.TryLock() {
		return nil, nil
	}
	ctx, cancel := context.WithCancelCause(parent)
	run := &runActivity{
		runUpdate: runUpdate{Stage: "Preparing album list"},
		ID:        rand.Text(), Scope: id, Started: time.Now(), Preview: preview, cancel: cancel,
	}
	d.active = run
	if !preview {
		d.wg.Add(1)
	}
	return run, ctx
}

// finishActivity releases the slot after the run has saved its final outcome.
func (d *dashboard) finishActivity(run *runActivity) {
	run.cancel(nil)
	d.mu.Lock()
	d.active = nil
	d.engine.mu.Unlock()
	d.mu.Unlock()
	if !run.Preview {
		d.wg.Done()
	}
}

// runActivity executes the active run with a reporter shared by both browser actions.
func (d *dashboard) runActivity(ctx context.Context, run *runActivity) ([]Result, error) {
	return d.engine.run(ctx, run.Scope, run.Preview, func(update runUpdate) {
		switch update.Stage {
		case "Syncing media", "Resolving iCloud media links", "Detaching removed memberships":
			if update.Total > 0 {
				percent := 100 * min(max(0, update.Done), update.Total) / update.Total
				update.Percent = &percent
			}
		}
		d.mu.Lock()
		run.runUpdate = update
		d.mu.Unlock()
	})
}

// activitySnapshot copies the active run for rendering without holding the lock.
func (d *dashboard) activitySnapshot() *runActivity {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.active == nil {
		return nil
	}
	snapshot := *d.active
	return &snapshot
}

// preview runs under the request context so leaving the page cancels it.
func (d *dashboard) preview(parent context.Context, id string) ([]Result, error) {
	run, ctx := d.beginActivity(parent, id, true)
	if run == nil {
		return nil, errBusy
	}
	defer d.finishActivity(run)
	return d.runActivity(ctx, run)
}

// stopSync cancels the exact background run named by an interactive request.
func (d *dashboard) stopSync(w http.ResponseWriter, r *http.Request) {
	if !d.validOrigin(r, true) {
		http.Error(w, "same-origin request required", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	d.mu.Lock()
	run := d.active
	if run == nil || run.Preview || run.ID != r.PostForm.Get("run_id") {
		d.mu.Unlock()
		http.Error(w, "that sync is no longer active", http.StatusConflict)
		return
	}
	run.Stopping = true
	run.cancel(errSyncStopped)
	d.mu.Unlock()
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// recordRunOutcome saves a browser run that ended outside album reconciliation.
func (d *dashboard) recordRunOutcome(ctx context.Context, result Result) {
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	store, err := openState(record, d.engine.cfg.DataDir, false)
	if err == nil {
		defer store.close()
		err = d.engine.recordResult(record, store, result.AlbumID, result)
	}
	if err != nil {
		d.engine.log.Error("record sync outcome", "error", err)
	}
}
