package syncapp

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
	_ "modernc.org/sqlite"
)

type itemState struct {
	AssetID           string
	Fingerprint       string
	MediaFingerprint  string
	MotionID          string
	MotionFingerprint string
	Absent            int
}

type albumState struct {
	RemoteID       string
	Hash           string
	MembershipHash string
	SourceIdentity string
	Mode           string
	Items          map[string]itemState
	Pending        map[string]itemState
	Owned          map[string]bool
}

// AlbumRename records the current and proposed Immich album names in a preview.
type AlbumRename struct {
	From string
	To   string
}

// AlbumBacklink is a planned description change. An empty URL removes the managed line.
type AlbumBacklink struct {
	URL string
}

// Result describes an actual run or an in-memory preview.
type Result struct {
	AlbumID       string
	Started       time.Time
	Finished      time.Time
	Photos        int
	Videos        int
	LivePhotos    int
	InventoryRead bool `json:",omitempty"`
	Processed     int  `json:",omitempty"`
	MissingMotion int
	Uploaded      int
	Reused        int
	Attached      int
	Detached      int
	Planned       int
	AlbumRename   *AlbumRename   `json:",omitempty"`
	AlbumBacklink *AlbumBacklink `json:",omitempty"`
	Stopped       bool           `json:",omitempty"`
	RetryAt       *time.Time     `json:",omitempty"`
	Error         string
	Warnings      []string
}

// inventoryAvailable recognizes measured counts, including older persisted runs.
func (r Result) inventoryAvailable() bool {
	return r.InventoryRead || r.Photos+r.Videos+r.LivePhotos > 0 || (r.Error == "" && !r.Stopped)
}

type stateStore struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS albums (id TEXT PRIMARY KEY, state TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS runs (
	id INTEGER PRIMARY KEY,
	album_id TEXT NOT NULL,
	result TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS runs_album ON runs(album_id, id DESC);
`

// openState leaves the filesystem untouched for preview, including a fresh data directory.
func openState(ctx context.Context, dir string, readOnly bool) (stateStore, error) {
	filename := filepath.Join(dir, "sync.sqlite")
	if readOnly {
		if _, err := os.Stat(filename); errors.Is(err, os.ErrNotExist) {
			return stateStore{}, nil
		} else if err != nil {
			return stateStore{}, err
		}
	} else if err := os.MkdirAll(dir, 0700); err != nil {
		return stateStore{}, err
	}
	absolute, err := filepath.Abs(filename)
	if err != nil {
		return stateStore{}, err
	}
	query := url.Values{"_pragma": {"busy_timeout(5000)"}}
	if readOnly {
		query.Set("mode", "ro")
	}
	dsn := url.URL{Scheme: "file", Path: absolute, RawQuery: query.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return stateStore{}, err
	}
	db.SetMaxOpenConns(1)
	if readOnly {
		err = db.PingContext(ctx)
	} else {
		_, err = db.ExecContext(ctx, schema)
	}
	if err != nil {
		_ = db.Close()
		return stateStore{}, err
	}
	return stateStore{db: db}, nil
}

// close releases SQLite resources when a connection was opened.
func (s stateStore) close() {
	if s.db != nil {
		_ = s.db.Close()
	}
}

// load recovers the previous complete snapshot and saved reconciliation progress.
func (s stateStore) load(ctx context.Context, id string) (albumState, error) {
	a := albumState{Items: make(map[string]itemState), Pending: make(map[string]itemState), Owned: make(map[string]bool)}
	if s.db == nil {
		return a, nil
	}
	var raw []byte
	err := s.db.QueryRowContext(ctx, "SELECT state FROM albums WHERE id=?", id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	return a, json.Unmarshal(raw, &a)
}

// save checkpoints changes immediately after each externally visible step.
func (s stateStore) save(ctx context.Context, id string, a albumState) error {
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO albums(id,state) VALUES (?,?) ON CONFLICT(id) DO UPDATE SET state=excluded.state", id, string(raw))
	return err
}

// record persists a finished sync result.
func (s stateStore) record(ctx context.Context, r Result) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO runs(album_id,result) VALUES (?,?)", r.AlbumID, string(raw))
	return err
}

// history returns recent runs in reverse chronological order.
func (s stateStore) history(ctx context.Context, id string) ([]Result, error) {
	if s.db == nil {
		return nil, nil
	}
	return s.readResults(ctx, "SELECT result FROM runs WHERE album_id=? ORDER BY id DESC LIMIT 10", id)
}

// recentRuns returns the newest sync results, including removed albums.
func (s stateStore) recentRuns(ctx context.Context) ([]Result, error) {
	if s.db == nil {
		return nil, nil
	}
	return s.readResults(ctx, "SELECT result FROM runs ORDER BY id DESC LIMIT 50")
}

// readResults decodes persisted sync results from a fixed query.
func (s stateStore) readResults(ctx context.Context, query string, args ...any) ([]Result, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var results []Result
	for rows.Next() {
		var raw []byte
		var r Result
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		results = append(results, r)
	}
	return results, rows.Err()
}

var errBusy = errors.New("another sync or preview is running")

// lockSync serializes writers sharing the same local state directory.
func lockSync(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "sync.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = lock.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errBusy
		}
		return nil, fmt.Errorf("lock sync state: %w", err)
	}
	return lock, nil
}
