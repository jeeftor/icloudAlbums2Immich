package syncapp

import (
	_ "embed"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"mime"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

//go:embed config.html
var configHTML string

var configTemplate = template.Must(template.New("configuration").Parse(configHTML))

type settingView struct {
	Key      string `json:"key"`
	Label    string `json:"-"`
	Value    string `json:"value"`
	Source   string `json:"source"`
	Editable bool   `json:"editable"`
}

type configurationView struct {
	Revision        string        `json:"revision"`
	Settings        []settingView `json:"settings"`
	Albums          []albumView   `json:"albums"`
	AlbumSource     string        `json:"album_source"`
	AlbumsEditable  bool          `json:"albums_editable"`
	Interval        settingView   `json:"-"`
	AlbumPrefix     settingView   `json:"-"`
	ImmichPublicURL settingView   `json:"-"`
}

type configPage struct {
	configurationView
	Error   string
	Version string
}

// configRoutes registers the dashboard forms and the JSON configuration API.
func (d *dashboard) configRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, r *http.Request) { d.renderConfig(w, r, http.StatusOK, "") })
	mux.HandleFunc("POST /config", d.formConfig)
	mux.HandleFunc("GET /api/config", d.readConfigAPI)
	mux.HandleFunc("PATCH /api/config", d.writeConfigAPI)
	mux.HandleFunc("GET /api/albums", d.readConfigAPI)
	mux.HandleFunc("GET /api/albums/{id}", d.readConfigAPI)
	mux.HandleFunc("POST /api/albums", d.writeConfigAPI)
	mux.HandleFunc("PATCH /api/albums/{id}", d.writeConfigAPI)
	mux.HandleFunc("DELETE /api/albums/{id}", d.writeConfigAPI)
}

// configView exposes settings provenance and a safe projection of the album list.
func (d *dashboard) configView() (configurationView, error) {
	snapshot, err := d.engine.configuration()
	if err != nil {
		return configurationView{}, err
	}
	current, startup := snapshot.config, d.engine.cfg
	view := configurationView{Revision: snapshot.revision, Albums: make([]albumView, 0, len(current.Albums))}
	writable := d.engine.live.writable()
	var saved map[string]any
	_ = yaml.Unmarshal(snapshot.raw, &saved)
	sourceOf := func(key, env string) string {
		if supplied(env) {
			return "environment"
		}
		for field := range saved {
			if strings.EqualFold(field, key) {
				return "file"
			}
		}
		return "default"
	}
	view.Interval = settingView{
		Key: "sync_interval", Label: "Sync interval", Value: current.Interval.String(), Source: sourceOf("sync_interval", "SYNC_INTERVAL"),
		Editable: writable && !supplied("SYNC_INTERVAL"),
	}
	_, prefixOverridden := os.LookupEnv("ALBUM_PREFIX")
	view.AlbumPrefix = settingView{
		Key: "album_prefix", Label: "Album name prefix", Value: current.albumPrefix(),
		Source: sourceOf("album_prefix", ""), Editable: writable && !prefixOverridden,
	}
	if prefixOverridden {
		view.AlbumPrefix.Source = "environment"
	}
	view.ImmichPublicURL = settingView{
		Key: "immich_public_url", Label: "Immich web URL", Value: current.ImmichPublicURL,
		Source: sourceOf("immich_public_url", "IMMICH_PUBLIC_URL"), Editable: writable && !supplied("IMMICH_PUBLIC_URL"),
	}
	view.Settings = []settingView{
		{Key: "immich_url", Label: "Immich URL", Value: startup.ImmichURL, Source: sourceOf("immich_url", "IMMICH_URL")},
		{Key: "public_origin", Label: "Dashboard origin", Value: startup.PublicOrigin, Source: sourceOf("public_origin", "PUBLIC_ORIGIN")},
		{Key: "port", Label: "HTTP port", Value: strconv.Itoa(startup.Port), Source: sourceOf("port", "PORT")},
		{Key: "data_dir", Label: "State directory", Value: startup.DataDir, Source: sourceOf("data_dir", "DATA_DIR")},
		{Key: "immich_api_key", Label: "Immich API key", Value: "Configured", Source: "environment"},
		view.Interval, view.AlbumPrefix, view.ImmichPublicURL,
	}
	if _, overridden := lookupAlbumsEnv(); overridden {
		view.AlbumSource = "environment"
	} else {
		view.AlbumSource = sourceOf("albums", "")
		view.AlbumsEditable = writable
	}
	for _, album := range current.Albums {
		view.Albums = append(view.Albums, viewAlbum(album, view.AlbumPrefix.Value))
	}
	return view, nil
}

// renderConfig displays the settings or a recoverable error after a failed edit.
func (d *dashboard) renderConfig(w http.ResponseWriter, r *http.Request, status int, message string) {
	view, err := d.configView()
	if err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := configTemplate.Execute(w, configPage{configurationView: view, Error: message, Version: d.version}); err != nil {
		d.engine.log.Error("configuration page render failed", "error", err)
	}
}

// formConfig turns a same-origin form submission into a shared configuration edit.
func (d *dashboard) formConfig(w http.ResponseWriter, r *http.Request) {
	if !d.validOrigin(r, true) {
		http.Error(w, "same-origin request required", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	name, link, mode := r.PostForm.Get("name"), r.PostForm.Get("url"), r.PostForm.Get("mode")
	edit := configChange{
		action: r.PostForm.Get("action"), id: r.PostForm.Get("id"),
		album: albumInput{Name: &name, URL: &link, Mode: &mode},
	}
	switch edit.action {
	case "interval":
		interval := r.PostForm.Get("interval")
		edit.action, edit.settings.Interval = "settings", &interval
	case "prefix":
		prefix := r.PostForm.Get("album_prefix")
		edit.action, edit.settings.AlbumPrefix = "settings", &prefix
	case "immich_public_url":
		webURL := r.PostForm.Get("immich_public_url")
		edit.action, edit.settings.ImmichPublicURL = "settings", &webURL
	case "add", "edit", "remove":
	default:
		http.Error(w, "unknown configuration action", http.StatusBadRequest)
		return
	}
	if _, err := d.engine.live.update(r.PostForm.Get("revision"), edit); err != nil {
		d.renderConfig(w, r, configStatus(err), err.Error())
		return
	}
	http.Redirect(w, r, "/config", http.StatusSeeOther)
}

// readConfigAPI lists settings or reads the requested album without revealing its share URL.
func (d *dashboard) readConfigAPI(w http.ResponseWriter, r *http.Request) {
	view, err := d.configView()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	setConfigETag(w, view.Revision)
	switch {
	case r.URL.Path == "/api/config":
		writeJSON(w, http.StatusOK, view)
	case r.URL.Path == "/api/albums":
		writeJSON(w, http.StatusOK, view.Albums)
	default:
		id := r.PathValue("id")
		index := slices.IndexFunc(view.Albums, func(a albumView) bool { return a.ID == id })
		if index == -1 {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": errUnknownAlbum.Error()})
			return
		}
		writeJSON(w, http.StatusOK, view.Albums[index])
	}
}

// writeConfigAPI applies a conditional JSON change through the same store as the editor.
func (d *dashboard) writeConfigAPI(w http.ResponseWriter, r *http.Request) {
	if !d.validOrigin(r, false) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "same-origin request required"})
		return
	}
	revision, err := strconv.Unquote(r.Header.Get("If-Match"))
	if err != nil || revision == "" {
		writeJSON(w, http.StatusPreconditionRequired, map[string]string{"error": "send the current configuration ETag in If-Match"})
		return
	}
	edit := configChange{id: r.PathValue("id")}
	var inputErr error
	switch {
	case r.URL.Path == "/api/config":
		edit.action = "settings"
		inputErr = readJSON(w, r, &edit.settings)
	case r.Method == http.MethodDelete:
		edit.action = "remove"
	default:
		edit.action = "edit"
		if r.Method == http.MethodPost {
			edit.action = "add"
		}
		inputErr = readJSON(w, r, &edit.album)
	}
	if inputErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": inputErr.Error()})
		return
	}
	id, err := d.engine.live.update(revision, edit)
	if err != nil {
		writeJSON(w, configStatus(err), map[string]string{"error": err.Error()})
		return
	}
	view, err := d.configView()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": err.Error()})
		return
	}
	setConfigETag(w, view.Revision)
	if edit.action == "remove" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if edit.action == "settings" {
		writeJSON(w, http.StatusOK, view)
		return
	}
	status := http.StatusOK
	if edit.action == "add" {
		w.Header().Set("Location", "/api/albums/"+id)
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]string{"id": id})
}

// configStatus maps shared edit errors to the corresponding HTTP status.
func configStatus(err error) int {
	switch {
	case errors.Is(err, errEnvOverride), errors.Is(err, errConfigReadOnly):
		return http.StatusConflict
	case errors.Is(err, errStaleConfig):
		return http.StatusPreconditionFailed
	case errors.Is(err, errUnknownAlbum):
		return http.StatusNotFound
	default:
		return http.StatusUnprocessableEntity
	}
}

// readJSON requires a single JSON object carrying only supported fields.
func readJSON(w http.ResponseWriter, r *http.Request, result any) error {
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != "application/json" {
		return errors.New("send Content-Type: application/json")
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(result); err != nil || decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid JSON request")
	}
	return nil
}

// writeJSON sends a JSON response with the supplied status.
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// setConfigETag marks a response with the current configuration revision.
func setConfigETag(w http.ResponseWriter, revision string) {
	if revision != "" {
		w.Header().Set("ETag", strconv.Quote(revision))
	}
}
