package syncapp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jeeftor/icloudAlbums2Immich/internal/icloud"
	"github.com/spf13/viper"
)

// Album configures a public source and its managed Immich album.
type Album struct {
	ID   string `mapstructure:"id" json:"id" yaml:"id"`
	Name string `mapstructure:"name" json:"name" yaml:"name"`
	URL  string `mapstructure:"url" json:"url" yaml:"url"`
	Mode string `mapstructure:"mode" json:"mode" yaml:"mode"`
}

// immichName returns the name a sync will apply to the managed destination.
func (a Album) immichName(prefix string) string {
	if prefix == "" {
		return a.Name
	}
	return prefix + " " + a.Name
}

// Config holds validated runtime settings.
type Config struct {
	ImmichURL               string        `mapstructure:"immich_url"`
	ImmichPublicURL         string        `mapstructure:"immich_public_url"`
	APIKey                  string        `mapstructure:"-"`
	MCPToken                string        `mapstructure:"-"`
	MCPAllowUnauthenticated bool          `mapstructure:"-"`
	TelegramBotToken        string        `mapstructure:"-" json:"-" yaml:"-"`
	TelegramChatID          string        `mapstructure:"-" json:"-" yaml:"-"`
	DataDir                 string        `mapstructure:"data_dir"`
	Port                    int           `mapstructure:"port"`
	PublicOrigin            string        `mapstructure:"public_origin"`
	Interval                time.Duration `mapstructure:"sync_interval"`
	AlbumPrefix             *string       `mapstructure:"album_prefix"`
	Albums                  []Album       `mapstructure:"albums"`
}

const defaultAlbumPrefix = "[iCloud]"

var albumID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
var envSettings = []string{"immich_url", "immich_public_url", "data_dir", "port", "public_origin", "sync_interval"}

// LoadConfig reads the saved file and applies explicit environment overrides.
func LoadConfig(file string) (Config, error) {
	var raw []byte
	if file != "" {
		var err error
		raw, err = os.ReadFile(file)
		if err != nil {
			return Config{}, fmt.Errorf("read configuration: %w", err)
		}
	}
	return decodeConfig(raw)
}

// decodeConfig resolves defaults, YAML, and process environment without exposing secrets.
func decodeConfig(raw []byte) (Config, error) {
	v := viper.New()
	v.SetConfigType("yaml")
	if len(bytes.TrimSpace(raw)) != 0 {
		if err := v.ReadConfig(bytes.NewReader(raw)); err != nil {
			return Config{}, errors.New("invalid YAML configuration")
		}
	}
	v.SetDefault("data_dir", "/data")
	v.SetDefault("port", 8080)
	v.SetDefault("sync_interval", "1h")
	for _, key := range envSettings {
		if err := v.BindEnv(key); err != nil {
			return Config{}, err
		}
	}
	albumsEnvironment, albumsOverride := lookupAlbumsEnv()
	if albumsOverride {
		v.Set("albums", []Album{})
	}
	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return cfg, errors.New("invalid configuration values")
	}
	cfg.APIKey = os.Getenv("IMMICH_API_KEY")
	cfg.MCPToken = os.Getenv("MCP_TOKEN")
	cfg.TelegramBotToken = strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN"))
	cfg.TelegramChatID = strings.TrimSpace(os.Getenv("TELEGRAM_CHAT_ID"))
	if value, ok := os.LookupEnv("ALBUM_PREFIX"); ok {
		cfg.AlbumPrefix = &value
	}
	if raw := os.Getenv("MCP_ALLOW_UNAUTHENTICATED"); raw != "" {
		allow, err := strconv.ParseBool(raw)
		if err != nil {
			return cfg, errors.New("MCP_ALLOW_UNAUTHENTICATED must be a boolean")
		}
		cfg.MCPAllowUnauthenticated = allow
	}
	if albumsOverride {
		if err := json.Unmarshal([]byte(albumsEnvironment), &cfg.Albums); err != nil || cfg.Albums == nil {
			return cfg, errors.New("ALBUMS_JSON must be a JSON array of albums")
		}
	}
	if !validHTTPURL(cfg.ImmichURL, false) || strings.TrimSpace(cfg.APIKey) == "" {
		return cfg, errors.New("an Immich HTTP(S) URL and IMMICH_API_KEY are required")
	}
	cfg.ImmichPublicURL = strings.TrimSpace(cfg.ImmichPublicURL)
	if cfg.ImmichPublicURL != "" && !validHTTPURL(cfg.ImmichPublicURL, false) {
		return cfg, errors.New("enter a browser-facing Immich HTTP(S) URL without credentials, a query, or a fragment")
	}
	if cfg.DataDir == "" || cfg.Port < 1 || cfg.Port > 65535 || cfg.Interval < 0 {
		return cfg, errors.New("invalid data directory, port, or sync interval")
	}
	if cfg.PublicOrigin != "" && !validHTTPURL(cfg.PublicOrigin, true) {
		return cfg, errors.New("public_origin must be an HTTP(S) origin without a path")
	}
	if err := validateAlbums(cfg.Albums); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// albumPrefix returns the effective prefix, preserving an explicit empty setting.
func (c Config) albumPrefix() string {
	if c.AlbumPrefix == nil {
		return defaultAlbumPrefix
	}
	return strings.TrimSpace(*c.AlbumPrefix)
}

// lookupAlbumsEnv treats an explicitly empty override as supplied and invalid.
func lookupAlbumsEnv() (string, bool) { return os.LookupEnv("ALBUMS_JSON") }

// validateAlbums normalizes editable fields and checks all album IDs and links.
func validateAlbums(albums []Album) error {
	ids := make(map[string]bool)
	for i := range albums {
		a := &albums[i]
		a.Name = strings.TrimSpace(a.Name)
		a.URL = strings.TrimSpace(a.URL)
		if !albumID.MatchString(a.ID) || ids[a.ID] || a.Name == "" {
			return fmt.Errorf("album %d requires a unique ID and a name", i+1)
		}
		if len(a.Name) > 255 {
			return fmt.Errorf("album %s: name exceeds 255 bytes", a.ID)
		}
		ids[a.ID] = true
		if _, _, err := icloud.ParseLink(a.URL); err != nil {
			return fmt.Errorf("album %s: %w", a.ID, err)
		}
		if a.Mode == "" {
			a.Mode = "keep"
		}
		if a.Mode != "keep" && a.Mode != "mirror" {
			return fmt.Errorf("album %s: expected keep or mirror mode", a.ID)
		}
	}
	return nil
}

// validHTTPURL validates URLs that carry API requests or identify browser origins.
func validHTTPURL(raw string, origin bool) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" &&
		u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && (!origin || u.Path == "")
}
