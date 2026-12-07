package syncapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/jeeftor/icloudAlbums2Immich/internal/icloud"
	"github.com/spf13/viper"
)

// Album configures a public source and its managed Immich album.
type Album struct {
	ID   string `mapstructure:"id" json:"id"`
	Name string `mapstructure:"name" json:"name"`
	URL  string `mapstructure:"url" json:"url"`
	Mode string `mapstructure:"mode" json:"mode"`
}

// Config holds validated runtime settings.
type Config struct {
	ImmichURL    string        `mapstructure:"immich_url"`
	APIKey       string        `mapstructure:"-"`
	DataDir      string        `mapstructure:"data_dir"`
	Port         int           `mapstructure:"port"`
	PublicOrigin string        `mapstructure:"public_origin"`
	Interval     time.Duration `mapstructure:"sync_interval"`
	Albums       []Album       `mapstructure:"albums"`
}

var albumID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// LoadConfig loads YAML settings and applies explicit environment overrides.
func LoadConfig(file string) (Config, error) {
	v := viper.New()
	v.SetConfigType("yaml")
	if file != "" {
		v.SetConfigFile(file)
		if err := v.ReadInConfig(); err != nil {
			return Config{}, fmt.Errorf("read YAML configuration: %w", err)
		}
	}
	v.SetDefault("data_dir", "/data")
	v.SetDefault("port", 8080)
	v.SetDefault("sync_interval", "1h")
	for _, key := range []string{"immich_url", "data_dir", "port", "public_origin", "sync_interval"} {
		if err := v.BindEnv(key); err != nil {
			return Config{}, err
		}
	}
	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return cfg, fmt.Errorf("decode configuration: %w", err)
	}
	cfg.APIKey = os.Getenv("IMMICH_API_KEY")
	if raw, ok := os.LookupEnv("ALBUMS_JSON"); ok {
		if err := json.Unmarshal([]byte(raw), &cfg.Albums); err != nil || cfg.Albums == nil {
			return cfg, errors.New("ALBUMS_JSON must be a JSON array of albums")
		}
	}
	if !validHTTPURL(cfg.ImmichURL, false) || strings.TrimSpace(cfg.APIKey) == "" {
		return cfg, errors.New("an Immich HTTP(S) URL and IMMICH_API_KEY are required")
	}
	if cfg.DataDir == "" || cfg.Port < 1 || cfg.Port > 65535 || cfg.Interval < 0 {
		return cfg, errors.New("invalid data directory, port, or sync interval")
	}
	if cfg.PublicOrigin != "" && !validHTTPURL(cfg.PublicOrigin, true) {
		return cfg, errors.New("public_origin must be an HTTP(S) origin without a path")
	}
	if len(cfg.Albums) == 0 {
		return cfg, errors.New("configure at least one album")
	}
	ids := make(map[string]bool)
	for i := range cfg.Albums {
		a := &cfg.Albums[i]
		a.Name = strings.TrimSpace(a.Name)
		if !albumID.MatchString(a.ID) || ids[a.ID] || a.Name == "" {
			return cfg, fmt.Errorf("album %d requires a unique ID and a name", i+1)
		}
		ids[a.ID] = true
		if _, _, err := icloud.ParseLink(a.URL); err != nil {
			return cfg, fmt.Errorf("album %s: %w", a.ID, err)
		}
		if a.Mode == "" {
			a.Mode = "keep"
		}
		if a.Mode != "keep" && a.Mode != "mirror" {
			return cfg, fmt.Errorf("album %s: expected keep or mirror mode", a.ID)
		}
	}
	return cfg, nil
}

// validHTTPURL validates URLs that carry API requests or identify browser origins.
func validHTTPURL(raw string, origin bool) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" &&
		u.User == nil && u.RawQuery == "" && !u.ForceQuery && u.Fragment == "" && (!origin || u.Path == "")
}
