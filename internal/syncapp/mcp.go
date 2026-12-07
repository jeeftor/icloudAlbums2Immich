package syncapp

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpAlbumID struct {
	AlbumID string `json:"album_id,omitempty" jsonschema:"Configured album ID"`
}

type mcpAlbums struct {
	Albums []albumView `json:"albums"`
}

type mcpStatus struct {
	Albums  []albumView `json:"albums"`
	Running bool        `json:"running"`
	Next    *time.Time  `json:"next_run,omitempty"`
}

type mcpResults struct {
	Runs  []Result `json:"runs"`
	Error string   `json:"error,omitempty"`
}

// mcpHandler serves read-only tools for authenticated or explicitly LAN-only clients.
func (d *dashboard) mcpHandler() http.Handler {
	server := mcp.NewServer(&mcp.Implementation{Name: "icloudAlbums2Immich"}, nil)
	mcp.AddTool(server, readTool("list_albums", "List configured albums and sync modes."), func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, mcpAlbums, error) {
		view, err := d.configView()
		return nil, mcpAlbums{Albums: view.Albums}, err
	})
	mcp.AddTool(server, readTool("get_sync_status", "Read the latest run and next scheduled sync."), func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, mcpStatus, error) {
		status, err := d.albumStatus(ctx)
		for i := range status {
			status[i].History = nil
		}
		d.mu.Lock()
		defer d.mu.Unlock()
		var next *time.Time
		if !d.next.IsZero() {
			value := d.next
			next = &value
		}
		return nil, mcpStatus{Albums: status, Running: d.active != nil && !d.active.Preview, Next: next}, err
	})
	mcp.AddTool(server, readTool("get_run_history", "Read recent runs for a configured album."), func(ctx context.Context, _ *mcp.CallToolRequest, input mcpAlbumID) (*mcp.CallToolResult, mcpResults, error) {
		status, err := d.albumStatus(ctx)
		if err != nil {
			return nil, mcpResults{}, err
		}
		for _, album := range status {
			if album.ID == input.AlbumID {
				return nil, mcpResults{Runs: append([]Result{}, album.History...)}, nil
			}
		}
		return nil, mcpResults{}, errUnknownAlbum
	})
	mcp.AddTool(server, readTool("preview_sync", "Preview a configured album or all albums without applying changes."), func(ctx context.Context, _ *mcp.CallToolRequest, input mcpAlbumID) (*mcp.CallToolResult, mcpResults, error) {
		results, err := d.engine.Run(ctx, input.AlbumID, true)
		view := mcpResults{Runs: append([]Result{}, results...)}
		if err != nil && len(results) > 0 {
			view.Error = err.Error()
			err = nil
		}
		return nil, view, err
	})
	stream := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, MaxRequestBodyBytes: 16 << 10,
	})
	cfg := d.engine.cfg
	token := sha256.Sum256([]byte(cfg.MCPToken))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !d.validOrigin(r, false) {
			http.Error(w, "invalid origin", http.StatusForbidden)
			return
		}
		if cfg.MCPToken == "" && cfg.MCPAllowUnauthenticated {
			peer, err := netip.ParseAddrPort(r.RemoteAddr)
			addr := peer.Addr().Unmap()
			if err != nil || (!addr.IsPrivate() && !addr.IsLoopback()) {
				http.Error(w, "private network peer required", http.StatusForbidden)
				return
			}
			stream.ServeHTTP(w, r)
			return
		}
		auth := r.Header.Values("Authorization")
		if len(auth) == 1 {
			scheme, value, _ := strings.Cut(auth[0], " ")
			supplied := sha256.Sum256([]byte(value))
			if strings.EqualFold(scheme, "Bearer") && subtle.ConstantTimeCompare(token[:], supplied[:]) == 1 {
				stream.ServeHTTP(w, r)
				return
			}
		}
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "MCP bearer token required", http.StatusUnauthorized)
	})
}

// readTool marks a tool as safe for inspection and preview.
func readTool(name, description string) *mcp.Tool {
	return &mcp.Tool{Name: name, Description: description, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}
}
