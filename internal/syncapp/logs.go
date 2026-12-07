package syncapp

import (
	_ "embed"
	"html/template"
	"net/http"
)

//go:embed logs.html
var logsHTML string

var logsTemplate = template.Must(template.New("logs").Funcs(pageFunctions).Parse(logsHTML))

type runLogEntry struct {
	Result
	Name string
}

// renderLogs shows persisted sync results even after an album is removed.
func (d *dashboard) renderLogs(w http.ResponseWriter, r *http.Request) {
	store, err := openState(r.Context(), d.engine.cfg.DataDir, true)
	if err != nil {
		http.Error(w, "Could not open sync logs", http.StatusServiceUnavailable)
		return
	}
	defer store.close()
	results, err := store.recentRuns(r.Context())
	if err != nil {
		http.Error(w, "Could not read sync logs", http.StatusServiceUnavailable)
		return
	}
	names := make(map[string]string)
	if snapshot, err := d.engine.configuration(); err == nil {
		for _, album := range snapshot.config.Albums {
			names[album.ID] = album.Name
		}
	}
	page := struct {
		Runs    []runLogEntry
		Version string
	}{Version: d.version}
	for _, result := range results {
		name := names[result.AlbumID]
		if name == "" {
			name = result.AlbumID
		}
		if name == "" {
			name = "All albums"
		}
		page.Runs = append(page.Runs, runLogEntry{Result: result, Name: name})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := logsTemplate.Execute(w, page); err != nil {
		d.engine.log.Error("logs page render failed", "error", err)
	}
}
