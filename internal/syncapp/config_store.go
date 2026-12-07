package syncapp

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jeeftor/icloudAlbums2Immich/internal/icloud"
	"go.yaml.in/yaml/v3"
	"golang.org/x/sys/unix"
)

var (
	errConfigReadOnly = errors.New("this configuration file is read-only")
	errEnvOverride    = errors.New("this setting is supplied by the environment")
	errStaleConfig    = errors.New("configuration changed since you opened it")
	errUnknownAlbum   = errors.New("unknown album")
)

type configStore struct {
	path    string
	changed chan time.Duration
}

type configChange struct {
	action   string
	id       string
	album    albumInput
	settings settingsInput
}

type settingsInput struct {
	Interval        *string `json:"sync_interval"`
	AlbumPrefix     *string `json:"album_prefix"`
	ImmichPublicURL *string `json:"immich_public_url"`
}

type albumInput struct {
	Name *string `json:"name"`
	URL  *string `json:"url"`
	Mode *string `json:"mode"`
}

type configSnapshot struct {
	config   Config
	revision string
	raw      []byte
}

// NewDashboardEngine initializes a missing config file and attaches its live settings.
func NewDashboardEngine(path string, logger *slog.Logger) (*Engine, error) {
	if path == "" {
		cfg, err := LoadConfig("")
		if err != nil {
			return nil, err
		}
		return NewEngine(cfg, logger), nil
	}
	store := &configStore{path: path, changed: make(chan time.Duration, 1)}
	snapshot, err := store.read()
	if errors.Is(err, os.ErrNotExist) {
		if err := store.seed(); err != nil {
			return nil, err
		}
		snapshot, err = store.read()
	}
	if err != nil {
		return nil, err
	}
	engine := NewEngine(snapshot.config, logger)
	engine.live = store
	return engine, nil
}

// seed creates the initial file once, excluding account and MCP credentials.
func (s *configStore) seed() error {
	cfg, err := decodeConfig(nil)
	if err != nil {
		return err
	}
	data, err := yaml.Marshal(map[string]any{
		"immich_url": cfg.ImmichURL, "public_origin": cfg.PublicOrigin,
		"port": cfg.Port, "data_dir": cfg.DataDir, "sync_interval": cfg.Interval.String(), "albums": cfg.Albums,
		"album_prefix":      cfg.albumPrefix(),
		"immich_public_url": cfg.ImmichPublicURL,
	})
	if err != nil {
		return err
	}
	if err := writeAtomicFile(s.path, data, false); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create configuration: %w", err)
	}
	return nil
}

// read loads the file once for a consistent view of settings and revision.
func (s *configStore) read() (configSnapshot, error) {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return configSnapshot{}, err
	}
	cfg, err := decodeConfig(raw)
	if err != nil {
		return configSnapshot{}, err
	}
	sum := sha256.Sum256(raw)
	return configSnapshot{config: cfg, revision: hex.EncodeToString(sum[:]), raw: raw}, nil
}

// writable checks both the configuration file and the parent needed for replacement.
func (s *configStore) writable() bool {
	return s != nil && unix.Access(s.path, unix.W_OK) == nil && unix.Access(filepath.Dir(s.path), unix.W_OK) == nil
}

// update applies a validated edit under the config file lock and checks the submitted revision.
func (s *configStore) update(revision string, edit configChange) (string, error) {
	if !s.writable() {
		return "", errConfigReadOnly
	}
	lock, err := os.OpenFile(s.path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return "", fmt.Errorf("open configuration lock: %w", err)
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return "", fmt.Errorf("lock configuration: %w", err)
	}
	current, err := s.read()
	if err != nil {
		return "", err
	}
	if current.revision != revision {
		return "", errStaleConfig
	}

	var id string
	var data []byte
	if edit.action == "settings" {
		data, err = editSettings(current.raw, edit.settings)
		if err != nil {
			return "", err
		}
	} else {
		if _, ok := lookupAlbumsEnv(); ok {
			return "", errEnvOverride
		}
		albums, newID, err := editAlbums(current.config.Albums, edit)
		if err != nil {
			return "", err
		}
		id = newID
		data, err = editYAML(current.raw, "albums", albums)
		if err != nil {
			return "", err
		}
	}
	next, err := decodeConfig(data)
	if err != nil {
		return "", err
	}
	if err := writeAtomicFile(s.path, data, true); err != nil {
		return "", fmt.Errorf("persist configuration: %w", err)
	}
	if edit.settings.Interval != nil {
		select {
		case <-s.changed:
		default:
		}
		s.changed <- next.Interval
	}
	return id, nil
}

// editSettings prepares a single YAML update for the requested live settings.
func editSettings(data []byte, settings settingsInput) ([]byte, error) {
	if settings.Interval == nil && settings.AlbumPrefix == nil && settings.ImmichPublicURL == nil {
		return nil, errors.New("provide at least one setting")
	}
	if settings.Interval != nil {
		if supplied("SYNC_INTERVAL") {
			return nil, errEnvOverride
		}
		interval, err := time.ParseDuration(*settings.Interval)
		if err != nil || interval < 0 {
			return nil, errors.New("enter a non-negative duration such as 1h, 30m, or 0")
		}
		data, err = editYAML(data, "sync_interval", interval.String())
		if err != nil {
			return nil, err
		}
	}
	if settings.AlbumPrefix != nil {
		if _, set := os.LookupEnv("ALBUM_PREFIX"); set {
			return nil, errEnvOverride
		}
		var err error
		data, err = editYAML(data, "album_prefix", strings.TrimSpace(*settings.AlbumPrefix))
		if err != nil {
			return nil, err
		}
	}
	if settings.ImmichPublicURL != nil {
		if supplied("IMMICH_PUBLIC_URL") {
			return nil, errEnvOverride
		}
		return editYAML(data, "immich_public_url", strings.TrimSpace(*settings.ImmichPublicURL))
	}
	return data, nil
}

// editAlbums applies a create, update, or remove operation to a copy of the list.
func editAlbums(existing []Album, edit configChange) ([]Album, string, error) {
	albums := append([]Album{}, existing...)
	index := slices.IndexFunc(albums, func(a Album) bool { return a.ID == edit.id })
	if edit.action != "add" && index == -1 {
		return nil, "", errUnknownAlbum
	}
	if edit.action == "remove" {
		return slices.Delete(albums, index, index+1), edit.id, nil
	}
	var album Album
	if edit.action == "add" {
		album.ID = strings.ToLower(rand.Text())
	} else {
		album = albums[index]
	}
	if edit.album.Name != nil {
		album.Name = *edit.album.Name
	}
	if edit.album.Mode != nil {
		album.Mode = *edit.album.Mode
	}
	if edit.album.URL != nil && strings.TrimSpace(*edit.album.URL) != "" {
		album.URL = strings.TrimSpace(*edit.album.URL)
	}
	if edit.action == "add" {
		albums = append(albums, album)
	} else {
		if sourceIdentity(album.URL) != sourceIdentity(albums[index].URL) {
			album.ID = strings.ToLower(rand.Text())
		}
		albums[index] = album
	}
	if err := validateAlbums(albums); err != nil {
		return nil, "", err
	}
	return albums, album.ID, nil
}

// sourceIdentity compares confirmed Apple link format and token without storing the token.
func sourceIdentity(link string) string {
	format, token, err := icloud.ParseLink(link)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(format + "\x00" + token))
	return hex.EncodeToString(sum[:])
}

// supplied reports whether Viper treats the environment setting as an override.
func supplied(key string) bool { return os.Getenv(key) != "" }

// editYAML replaces one setting and preserves the rest of the document.
func editYAML(raw []byte, key string, value any) ([]byte, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(raw, &document); err != nil {
		return nil, errors.New("invalid YAML configuration")
	}
	if len(document.Content) == 0 {
		document.Kind = yaml.DocumentNode
		document.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	mapping := document.Content[0]
	if mapping.Kind == yaml.ScalarNode && mapping.Tag == "!!null" {
		mapping.Kind, mapping.Tag, mapping.Value = yaml.MappingNode, "!!map", ""
	}
	if mapping.Kind != yaml.MappingNode {
		return nil, errors.New("configuration must be a YAML mapping")
	}
	var replacement yaml.Node
	if err := replacement.Encode(value); err != nil {
		return nil, err
	}
	for i := 0; i < len(mapping.Content); i += 2 {
		if strings.EqualFold(mapping.Content[i].Value, key) {
			old := mapping.Content[i+1]
			replacement.HeadComment, replacement.LineComment, replacement.FootComment = old.HeadComment, old.LineComment, old.FootComment
			mapping.Content[i+1] = &replacement
			return yaml.Marshal(&document)
		}
	}
	mapping.Content = append(mapping.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, &replacement)
	return yaml.Marshal(&document)
}

// writeAtomicFile commits a private, fully written file within the destination directory.
func writeAtomicFile(path string, data []byte, replace bool) error {
	directory := filepath.Dir(path)
	file, err := os.CreateTemp(directory, ".write-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if replace {
		return os.Rename(file.Name(), path)
	}
	return os.Link(file.Name(), path)
}
