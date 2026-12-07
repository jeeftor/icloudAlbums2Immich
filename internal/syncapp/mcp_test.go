package syncapp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jeeftor/icloudAlbums2Immich/internal/icloud"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestMCPReadOnlyTools exercises discovery, authentication, and live tool results through the Go SDK.
func TestMCPReadOnlyTools(t *testing.T) {
	e, source, remote := newFixture(t, "keep")
	source.items = icloud.Snapshot{photo("first", "first.jpg")}
	runOK(t, e, false)
	remote.album.AlbumName = "Old album name"
	source.items = append(source.items, photo("second", "second.jpg"))
	d := &dashboard{engine: e, ctx: t.Context()}
	if w := configRequest(d.handler(), "GET", "/mcp", "", "", ""); w.Code != 404 {
		t.Fatalf("MCP should be disabled without a token: %d", w.Code)
	}
	e.cfg.MCPToken = "separate-fixture-mcp-token"
	e.cfg.MCPAllowUnauthenticated = true
	server := httptest.NewServer(d.handler())
	defer server.Close()

	resp, err := server.Client().Get(server.URL + "/mcp")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated MCP: %d", resp.StatusCode)
	}
	denied := configRequest(d.handler(), "POST", "/mcp", "", "", "https://other.example.org")
	if denied.Code != http.StatusForbidden {
		t.Fatalf("cross-origin MCP: %d", denied.Code)
	}
	httpClient := server.Client()
	httpClient.Transport = fixtureTransport(func(req *http.Request) (*http.Response, error) {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+e.cfg.MCPToken)
		return http.DefaultTransport.RoundTrip(req)
	})
	client := mcp.NewClient(&mcp.Implementation{Name: "acceptance"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: server.URL + "/mcp", HTTPClient: httpClient, DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"get_run_history", "get_sync_status", "list_albums", "preview_sync"}) {
		t.Fatalf("unexpected tools: %v", names)
	}
	before := len(remote.events)
	for _, name := range names {
		args := map[string]string{}
		if name == "preview_sync" || name == "get_run_history" {
			args["album_id"] = "test"
		}
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("%s: %v %+v", name, err, result)
		}
		body, err := json.Marshal(result.StructuredContent)
		if err != nil || strings.Contains(string(body), "icloud.com") || strings.Contains(string(body), e.cfg.MCPToken) {
			t.Fatalf("%s exposed private configuration", name)
		}
		if name == "preview_sync" && (!strings.Contains(string(body), `"Planned":1`) ||
			!strings.Contains(string(body), `"AlbumRename":{"From":"Old album name","To":"[iCloud] Family"}`)) {
			t.Fatalf("preview did not plan the new item and album rename: %s", body)
		}
	}
	if len(remote.events) != before {
		t.Fatal("read-only MCP tools modified Immich")
	}
}

// TestMCPPrivatePeers verifies LAN mode authenticates the network peer and origin.
func TestMCPPrivatePeers(t *testing.T) {
	e, _, _ := newFixture(t, "keep")
	e.cfg.MCPAllowUnauthenticated = true
	handler := (&dashboard{engine: e, ctx: t.Context()}).handler()
	for _, tc := range []struct {
		name   string
		peer   string
		origin string
		want   int
	}{
		{"loopback", "127.0.0.1:4567", "", http.StatusOK},
		{"private IPv4", "192.168.1.20:4567", "", http.StatusOK},
		{"mapped IPv4", "[::ffff:192.168.1.20]:4567", "", http.StatusOK},
		{"private IPv6", "[fd00::20]:4567", "", http.StatusOK},
		{"public IPv4", "203.0.113.20:4567", "", http.StatusForbidden},
		{"public IPv6", "[2001:db8::20]:4567", "", http.StatusForbidden},
		{"invalid peer", "unknown", "", http.StatusForbidden},
		{"foreign origin", "192.168.1.20:4567", "https://other.example.org", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(
				`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`,
			))
			request.RemoteAddr = tc.peer
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Accept", "application/json, text/event-stream")
			request.Header.Set("X-Forwarded-For", "192.168.1.20")
			if tc.origin != "" {
				request.Header.Set("Origin", tc.origin)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tc.want || (tc.want == http.StatusOK && !strings.Contains(response.Body.String(), "list_albums")) {
				t.Fatalf("got %d, want %d: %s", response.Code, tc.want, response.Body.String())
			}
		})
	}
}
