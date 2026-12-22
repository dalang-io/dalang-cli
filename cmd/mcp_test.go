package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dalang-io/dalang-cli/internal/api"
	"github.com/dalang-io/dalang-cli/internal/config"
	"github.com/dalang-io/dalang-cli/internal/tunnel"
	"github.com/gorilla/websocket"
)

func mcpFindTool(t *testing.T, s *mcpServer, name string) mcpTool {
	t.Helper()
	idx, ok := s.index[name]
	if !ok {
		t.Fatalf("tool %q is not registered", name)
	}
	return s.tools[idx]
}

func mcpCallTool(t *testing.T, s *mcpServer, name string, args map[string]any) mcpToolCallResult {
	t.Helper()
	return s.runTool(mcpFindTool(t, s, name), args)
}

func mcpResultText(t *testing.T, res mcpToolCallResult) string {
	t.Helper()
	if len(res.Content) != 1 || res.Content[0].Type != "text" {
		t.Fatalf("unexpected tool content: %+v", res.Content)
	}
	return res.Content[0].Text
}

// TestMCPStdioFraming drives the server over newline-delimited JSON-RPC exactly
// as an MCP client would and checks stdout carries only protocol messages.
func TestMCPStdioFraming(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	lines := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"initialize","params":{"protocolVersion":"2026-07-28"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`,
		`{"jsonrpc":"2.0","id":5,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"tunnel_list","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"tunnel_stop","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"no/such"}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"nope","arguments":{}}}`,
		`not json at all`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"tunnel_start","arguments":{"local_url":"ftp://localhost:21"}}}`,
	}
	input := strings.Join(lines, "\n") + "\n"

	var out, errOut bytes.Buffer
	srv := newMCPServer(strings.NewReader(input), &out, &errOut)
	if err := srv.Serve(context.Background()); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	rawLines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(rawLines) != len(lines)-1 {
		t.Fatalf("got %d response lines, want %d:\n%s", len(rawLines), len(lines)-1, out.String())
	}

	type resp struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   *mcpError       `json:"error"`
	}
	resps := make([]resp, len(rawLines))
	for i, line := range rawLines {
		if err := json.Unmarshal([]byte(line), &resps[i]); err != nil {
			t.Fatalf("response line %d is not JSON: %q: %v", i, line, err)
		}
		if resps[i].JSONRPC != "2.0" {
			t.Fatalf("response %d has jsonrpc %q", i, resps[i].JSONRPC)
		}
	}

	initResult := func(id int) map[string]any {
		t.Helper()
		for _, r := range resps {
			if string(r.ID) == fmt.Sprint(id) {
				var m map[string]any
				if err := json.Unmarshal(r.Result, &m); err != nil {
					t.Fatalf("id %d result: %v", id, err)
				}
				return m
			}
		}
		t.Fatalf("no response for id %d", id)
		return nil
	}

	if got := initResult(1)["protocolVersion"]; got != "2024-11-05" {
		t.Fatalf("negotiated protocolVersion = %v, want 2024-11-05", got)
	}
	if got := initResult(2)["protocolVersion"]; got != "2025-03-26" {
		t.Fatalf("negotiated protocolVersion = %v, want 2025-03-26", got)
	}
	if got := initResult(3)["protocolVersion"]; got != "2026-07-28" {
		t.Fatalf("negotiated protocolVersion = %v, want 2026-07-28", got)
	}
	if got := initResult(4)["protocolVersion"]; got != mcpSupportedVersions[len(mcpSupportedVersions)-1] {
		t.Fatalf("unknown protocolVersion negotiated to %v", got)
	}
	init1 := initResult(1)
	info, _ := init1["serverInfo"].(map[string]any)
	if info == nil || info["name"] != "dalang" {
		t.Fatalf("serverInfo = %v", init1["serverInfo"])
	}

	byID := func(id string) resp {
		t.Helper()
		for _, r := range resps {
			if string(r.ID) == id {
				return r
			}
		}
		t.Fatalf("missing response id %s", id)
		return resp{}
	}
	if byID("5").Error != nil {
		t.Fatalf("ping returned error: %+v", byID("5").Error)
	}

	var list struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(byID("6").Result, &list); err != nil {
		t.Fatalf("tools/list: %v", err)
	}
	names := map[string]bool{}
	for _, tool := range list.Tools {
		names[tool.Name] = true
		if tool.InputSchema["type"] != "object" {
			t.Fatalf("tool %s has no object inputSchema", tool.Name)
		}
	}
	for _, want := range []string{
		"tunnel_start", "tunnel_list", "tunnel_stop",
		"vps_list", "vps_get", "vps_usage", "vps_action", "vps_rename",
		"vps_snapshots_list", "vps_snapshot_create", "vps_snapshot_delete",
		"vps_exec", "vps_file_list", "vps_backup_list", "vps_backup_start",
	} {
		if !names[want] {
			t.Errorf("tools/list is missing %q", want)
		}
	}
	for _, forbidden := range []string{"vps_delete", "vps_order", "vps_upgrade", "vps_create"} {
		if names[forbidden] {
			t.Errorf("tools/list exposes unsafe tool %q", forbidden)
		}
	}

	var listCall mcpToolCallResult
	if err := json.Unmarshal(byID("7").Result, &listCall); err != nil {
		t.Fatalf("tunnel_list tools/call: %v", err)
	}
	if listCall.IsError || strings.TrimSpace(mcpResultText(t, listCall)) != "[]" {
		t.Fatalf("tunnel_list result = %+v", listCall)
	}

	var stopCall mcpToolCallResult
	if err := json.Unmarshal(byID("8").Result, &stopCall); err != nil {
		t.Fatalf("tunnel_stop tools/call: %v", err)
	}
	if !stopCall.IsError || !strings.Contains(mcpResultText(t, stopCall), "id") {
		t.Fatalf("tunnel_stop missing-id result = %+v", stopCall)
	}

	if e := byID("9").Error; e == nil || e.Code != -32601 {
		t.Fatalf("unknown method error = %+v, want -32601", e)
	}
	if e := byID("10").Error; e == nil || e.Code != -32602 {
		t.Fatalf("unknown tool error = %+v, want -32602", e)
	}

	var parseErr resp
	for _, r := range resps {
		if r.Error != nil && r.Error.Code == -32700 {
			parseErr = r
		}
	}
	if parseErr.Error == nil {
		t.Fatal("invalid JSON line did not produce a -32700 parse error")
	}

	var startCall mcpToolCallResult
	if err := json.Unmarshal(byID("11").Result, &startCall); err != nil {
		t.Fatalf("tunnel_start tools/call: %v", err)
	}
	if !startCall.IsError || !strings.Contains(mcpResultText(t, startCall), "only http and https") {
		t.Fatalf("tunnel_start invalid URL result = %+v", startCall)
	}
}

// --- fake tunnel server -----------------------------------------------------

type mcpFakeConn struct {
	conn  *websocket.Conn
	hello tunnel.Hello
	done  chan struct{}
}

func (c *mcpFakeConn) finish() {
	select {
	case <-c.done:
	default:
		close(c.done)
	}
}

func (c *mcpFakeConn) send(t *testing.T, frame any) {
	t.Helper()
	data, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("marshal frame: %v", err)
	}
	if err := c.conn.WriteMessage(websocket.TextMessage, data); err != nil {
		t.Fatalf("write frame: %v", err)
	}
}

type mcpFakeTunnel struct {
	srv   *httptest.Server
	wsURL string
	conns chan *mcpFakeConn
}

func newMCPFakeTunnel(t *testing.T) *mcpFakeTunnel {
	t.Helper()
	ft := &mcpFakeTunnel{conns: make(chan *mcpFakeConn, 8)}
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	ft.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		_, data, err := c.ReadMessage()
		if err != nil {
			c.Close()
			return
		}
		var h tunnel.Hello
		if err := json.Unmarshal(data, &h); err != nil {
			c.Close()
			return
		}
		sc := &mcpFakeConn{conn: c, hello: h, done: make(chan struct{})}
		ft.conns <- sc
		<-sc.done
		c.Close()
	}))
	t.Cleanup(ft.srv.Close)
	ft.wsURL = "ws" + strings.TrimPrefix(ft.srv.URL, "http") + "/_tunnel/connect"
	return ft
}

func (ft *mcpFakeTunnel) accept(t *testing.T) *mcpFakeConn {
	t.Helper()
	select {
	case sc := <-ft.conns:
		t.Cleanup(sc.finish)
		return sc
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for tunnel client connection")
		return nil
	}
}

type mcpStartResult struct {
	val any
	err error
}

func mcpStartAsync(m *mcpTunnelManager, args map[string]any) <-chan mcpStartResult {
	ch := make(chan mcpStartResult, 1)
	go func() {
		v, err := m.start(args)
		ch <- mcpStartResult{val: v, err: err}
	}()
	return ch
}

func mcpAwaitStart(t *testing.T, ch <-chan mcpStartResult) mcpStartResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for tunnel_start")
		return mcpStartResult{}
	}
}

func mcpAssignedFrame(label string) map[string]any {
	return map[string]any{
		"type":                   tunnel.TypeAssigned,
		"label":                  label,
		"url":                    "https://" + label + "." + tunnel.Domain,
		"expires_at":             time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
		"max_body_bytes":         10 << 20,
		"reclaim_token":          "reclaim-" + label,
		"reclaim_window_seconds": 21600,
	}
}

func TestMCPTunnelStartListStop(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("DALANG_TUNNEL_URL", "")

	ft := newMCPFakeTunnel(t)
	var errOut bytes.Buffer
	mgr := newMCPTunnelManager(&errOut, tunnel.New)
	t.Cleanup(func() { _ = mgr.shutdown() })

	ch := mcpStartAsync(mgr, map[string]any{"local_url": "localhost:8000", "server_url": ft.wsURL})
	sc := ft.accept(t)
	if sc.hello.Type != tunnel.TypeHello || sc.hello.Version != tunnel.ProtocolVersion {
		t.Fatalf("hello = %+v", sc.hello)
	}
	if sc.hello.LocalURL != "http://localhost:8000" {
		t.Fatalf("hello.local_url = %q", sc.hello.LocalURL)
	}
	if sc.hello.Token != "" {
		t.Fatalf("expected anonymous hello, got token %q", sc.hello.Token)
	}
	sc.send(t, mcpAssignedFrame("kucing-makan-ikan"))

	res := mcpAwaitStart(t, ch)
	if res.err != nil {
		t.Fatalf("tunnel_start: %v", res.err)
	}
	started, ok := res.val.(mcpTunnelInfo)
	if !ok {
		t.Fatalf("tunnel_start returned %T", res.val)
	}
	if started.ID == "" || started.Label != "kucing-makan-ikan" {
		t.Fatalf("started = %+v", started)
	}
	if started.URL != "https://kucing-makan-ikan."+tunnel.Domain || started.LocalURL != "http://localhost:8000" {
		t.Fatalf("started = %+v", started)
	}
	if started.Authenticated {
		t.Fatalf("anonymous tunnel reported authenticated: %+v", started)
	}
	if !started.Connected {
		t.Fatalf("started tunnel is not connected: %+v", started)
	}
	if started.ExpiresAt == "" {
		t.Fatalf("started tunnel has no expires_at: %+v", started)
	}

	// The reclaim token must be persisted for future `dalang tunnel --subdomain`.
	ticket, ok := config.GetTunnelReclaim("kucing-makan-ikan")
	if !ok || ticket.ReclaimToken != "reclaim-kucing-makan-ikan" {
		t.Fatalf("reclaim ticket = %+v (ok=%v)", ticket, ok)
	}

	list, ok := mgr.list().([]mcpTunnelInfo)
	if !ok {
		t.Fatalf("mgr.list() returned %T", mgr.list())
	}
	if len(list) != 1 || list[0].ID != started.ID || !list[0].Connected || list[0].Requests != 0 {
		t.Fatalf("tunnel_list = %+v", list)
	}

	stopped, err := mgr.stopByID(started.ID)
	if err != nil {
		t.Fatalf("tunnel_stop: %v", err)
	}
	stoppedMap, _ := stopped.(map[string]any)
	if stoppedMap["stopped"] != true || stoppedMap["id"] != started.ID {
		t.Fatalf("tunnel_stop result = %+v", stopped)
	}
	if l := mgr.list().([]mcpTunnelInfo); len(l) != 0 {
		t.Fatalf("tunnel_list after stop = %+v", l)
	}
	if _, err := mgr.stopByID(started.ID); err == nil {
		t.Fatal("stopping an unknown tunnel should fail")
	}
	if !strings.Contains(errOut.String(), "tunnel:") {
		t.Fatalf("expected diagnostics on stderr, got %q", errOut.String())
	}
}

func TestMCPTunnelShutdownStopsActiveTunnels(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("DALANG_TUNNEL_URL", "")

	ft := newMCPFakeTunnel(t)
	mgr := newMCPTunnelManager(io.Discard, tunnel.New)

	ch := mcpStartAsync(mgr, map[string]any{"local_url": "http://127.0.0.1:1", "server_url": ft.wsURL})
	sc := ft.accept(t)
	sc.send(t, mcpAssignedFrame("satu-dua-tiga"))
	res := mcpAwaitStart(t, ch)
	if res.err != nil {
		t.Fatalf("tunnel_start: %v", res.err)
	}
	started := res.val.(mcpTunnelInfo)

	if err := mgr.shutdown(); err != nil {
		t.Fatalf("shutdown: %v", err)
	}
	list := mgr.list().([]mcpTunnelInfo)
	if len(list) != 1 || list[0].ID != started.ID || list[0].Connected {
		t.Fatalf("tunnel_list after shutdown = %+v", list)
	}
	if _, err := mgr.start(map[string]any{"local_url": "http://127.0.0.1:1", "server_url": ft.wsURL}); err == nil {
		t.Fatal("tunnel_start after shutdown should fail")
	}
	if err := mgr.shutdown(); err != nil {
		t.Fatalf("second shutdown: %v", err)
	}
}

func TestMCPTunnelStaleLoginFallsBackToAnonymous(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("DALANG_TUNNEL_URL", "")
	if err := config.SaveCredentials(&config.Credentials{AccessToken: "stale-token"}); err != nil {
		t.Fatalf("SaveCredentials: %v", err)
	}

	ft := newMCPFakeTunnel(t)
	mgr := newMCPTunnelManager(io.Discard, tunnel.New)
	t.Cleanup(func() { _ = mgr.shutdown() })

	ch := mcpStartAsync(mgr, map[string]any{"local_url": "http://127.0.0.1:1", "server_url": ft.wsURL})

	first := ft.accept(t)
	if first.hello.Token != "stale-token" {
		t.Fatalf("first hello token = %q, want stored token", first.hello.Token)
	}
	first.send(t, map[string]any{
		"type":    tunnel.TypeError,
		"code":    tunnel.CodeBadRequest,
		"message": "token rejected",
	})
	first.finish()

	second := ft.accept(t)
	if second.hello.Token != "" {
		t.Fatalf("anonymous retry hello token = %q, want empty", second.hello.Token)
	}
	second.send(t, mcpAssignedFrame("anon-anon-anon"))

	res := mcpAwaitStart(t, ch)
	if res.err != nil {
		t.Fatalf("tunnel_start: %v", res.err)
	}
	info := res.val.(mcpTunnelInfo)
	if info.Authenticated {
		t.Fatalf("fallback tunnel reported authenticated: %+v", info)
	}
	if info.Label != "anon-anon-anon" {
		t.Fatalf("label = %q", info.Label)
	}
}

// --- fake VPS API -----------------------------------------------------------

type mcpRecordedRequest struct {
	method string
	path   string
	query  string
	auth   string
	body   []byte
}

type mcpFakeAPI struct {
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []mcpRecordedRequest
}

func newMCPFakeAPI(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, body []byte)) *mcpFakeAPI {
	t.Helper()
	f := &mcpFakeAPI{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, mcpRecordedRequest{
			method: r.Method,
			path:   r.URL.Path,
			query:  r.URL.RawQuery,
			auth:   r.Header.Get("Authorization"),
			body:   body,
		})
		f.mu.Unlock()
		if handler != nil {
			handler(w, r, body)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/vps/list" {
			fmt.Fprint(w, `{"success":true,"data":[{"id":"vps-1","name":"MyVM","display_name":"My VM","status":"RUNNING","ipv4_public":"203.0.113.10","region":"jkt","vcpu":2,"ram":2048,"storage":40,"price":150000,"expired_at":"2027-01-01"}]}`)
			return
		}
		if r.URL.Path == "/vps/detail" {
			fmt.Fprint(w, `{"success":true,"data":{"id":"vps-1","display_name":"My VM","note":"detail-payload"}}`)
			return
		}
		if r.URL.Path == "/vps/usage" {
			fmt.Fprint(w, `{"success":true,"data":{"cpu_seconds":1.5,"memory_used":100,"memory_total":2048}}`)
			return
		}
		if r.URL.Path == "/vps/session/exec" {
			fmt.Fprint(w, `{"success":true,"data":{"output":"hello\n","exit_code":0}}`)
			return
		}
		fmt.Fprint(w, `{"success":true,"data":{"ok":true},"message":"done"}`)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *mcpFakeAPI) requests() []mcpRecordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]mcpRecordedRequest, len(f.reqs))
	copy(out, f.reqs)
	return out
}

func newMCPTestServer(f *mcpFakeAPI, errOut io.Writer) *mcpServer {
	s := newMCPServer(strings.NewReader(""), io.Discard, errOut)
	s.newAPI = func() (*api.Client, error) {
		return &api.Client{
			BaseURL:    f.srv.URL,
			Token:      "test-token",
			HTTPClient: f.srv.Client(),
		}, nil
	}
	return s
}

func TestMCPVPSTools(t *testing.T) {
	tests := []struct {
		name       string
		tool       string
		args       map[string]any
		wantMethod string
		wantPath   string
		wantQuery  string
		wantBody   map[string]any
		wantText   string
	}{
		{
			name: "list", tool: "vps_list", args: map[string]any{},
			wantMethod: "GET", wantPath: "/vps/list", wantText: `"display_name": "My VM"`,
		},
		{
			name: "get", tool: "vps_get", args: map[string]any{"vps": "MyVM"},
			wantMethod: "GET", wantPath: "/vps/detail", wantQuery: "vps_id=vps-1", wantText: "detail-payload",
		},
		{
			name: "usage", tool: "vps_usage", args: map[string]any{"vps": "My VM"},
			wantMethod: "GET", wantPath: "/vps/usage", wantQuery: "vps_id=vps-1", wantText: "memory_total",
		},
		{
			name: "action", tool: "vps_action", args: map[string]any{"vps": "MyVM", "action": "restart"},
			wantMethod: "POST", wantPath: "/vps/action",
			wantBody: map[string]any{"vps_id": "vps-1", "action": "restart"},
		},
		{
			name: "rename", tool: "vps_rename", args: map[string]any{"vps": "MyVM", "name": "Renamed"},
			wantMethod: "POST", wantPath: "/vps/update-name",
			wantBody: map[string]any{"vps_id": "vps-1", "display_name": "Renamed"},
		},
		{
			name: "snapshots list", tool: "vps_snapshots_list", args: map[string]any{"vps": "MyVM"},
			wantMethod: "GET", wantPath: "/vps/snapshots", wantQuery: "vps_id=vps-1",
		},
		{
			name: "snapshot create", tool: "vps_snapshot_create", args: map[string]any{"vps": "MyVM", "name": "before-upgrade"},
			wantMethod: "POST", wantPath: "/vps/snapshots/create",
			wantBody: map[string]any{"vps_id": "vps-1", "name": "before-upgrade"},
		},
		{
			name: "snapshot delete by id", tool: "vps_snapshot_delete", args: map[string]any{"vps": "MyVM", "snapshot_id": "snap-9"},
			wantMethod: "POST", wantPath: "/vps/snapshots/delete",
			wantBody: map[string]any{"vps_id": "vps-1", "snapshot_name": "snap-9"},
		},
		{
			name: "exec", tool: "vps_exec", args: map[string]any{"vps": "MyVM", "command": "ls -la"},
			wantMethod: "POST", wantPath: "/vps/session/exec",
			wantBody: map[string]any{"uuid": "vps-1", "command": "ls -la"}, wantText: "hello",
		},
		{
			name: "file list", tool: "vps_file_list", args: map[string]any{"vps": "MyVM", "path": "/etc"},
			wantMethod: "GET", wantPath: "/vps/file/list", wantQuery: "vps_id=vps-1&remote_path=%2Fetc",
		},
		{
			name: "file list default path", tool: "vps_file_list", args: map[string]any{"vps": "MyVM"},
			wantMethod: "GET", wantPath: "/vps/file/list", wantQuery: "vps_id=vps-1&remote_path=%2F",
		},
		{
			name: "backup list", tool: "vps_backup_list", args: map[string]any{"vps": "MyVM"},
			wantMethod: "GET", wantPath: "/vps/snapshots/backup/list", wantQuery: "vps_id=vps-1",
		},
		{
			name: "backup start", tool: "vps_backup_start", args: map[string]any{"vps": "MyVM", "snapshot_name": "before-upgrade"},
			wantMethod: "POST", wantPath: "/vps/snapshots/backup/start",
			wantBody: map[string]any{"vps_id": "vps-1", "snapshot_name": "before-upgrade"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newMCPFakeAPI(t, nil)
			srv := newMCPTestServer(api, io.Discard)

			res := mcpCallTool(t, srv, tt.tool, tt.args)
			if res.IsError {
				t.Fatalf("%s returned isError: %s", tt.tool, mcpResultText(t, res))
			}
			text := mcpResultText(t, res)
			if tt.wantText != "" && !strings.Contains(text, tt.wantText) {
				t.Fatalf("result text %q does not contain %q", text, tt.wantText)
			}

			reqs := api.requests()
			if len(reqs) == 0 {
				t.Fatal("no API request was made")
			}
			for _, r := range reqs {
				if r.auth != "Bearer test-token" {
					t.Fatalf("request %s %s had Authorization %q", r.method, r.path, r.auth)
				}
			}
			last := reqs[len(reqs)-1]
			if last.method != tt.wantMethod || last.path != tt.wantPath {
				t.Fatalf("last request = %s %s, want %s %s", last.method, last.path, tt.wantMethod, tt.wantPath)
			}
			if last.query != tt.wantQuery {
				t.Fatalf("query = %q, want %q", last.query, tt.wantQuery)
			}
			if tt.wantBody != nil {
				var got map[string]any
				if err := json.Unmarshal(last.body, &got); err != nil {
					t.Fatalf("request body %q: %v", last.body, err)
				}
				if !reflect.DeepEqual(got, tt.wantBody) {
					t.Fatalf("body = %#v, want %#v", got, tt.wantBody)
				}
			}
			// Every per-VPS tool resolves the target through /vps/list first.
			if tt.tool != "vps_list" {
				if reqs[0].path != "/vps/list" {
					t.Fatalf("first request = %s, want /vps/list lookup", reqs[0].path)
				}
			}
		})
	}
}

func TestMCPVPSToolValidationErrors(t *testing.T) {
	tests := []struct {
		name string
		tool string
		args map[string]any
		want string
	}{
		{"missing vps", "vps_get", map[string]any{}, `missing required argument "vps"`},
		{"empty vps", "vps_usage", map[string]any{"vps": ""}, `must not be empty`},
		{"bad action", "vps_action", map[string]any{"vps": "MyVM", "action": "delete"}, "invalid action"},
		{"missing command", "vps_exec", map[string]any{"vps": "MyVM"}, `missing required argument "command"`},
		{"empty rename", "vps_rename", map[string]any{"vps": "MyVM", "name": "  "}, `must not be empty`},
		{"snapshot delete needs target", "vps_snapshot_delete", map[string]any{"vps": "MyVM"}, "snapshot_id"},
		{"wrong type", "vps_file_list", map[string]any{"vps": 42}, `argument "vps" must be a string`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newMCPFakeAPI(t, nil)
			srv := newMCPTestServer(api, io.Discard)
			res := mcpCallTool(t, srv, tt.tool, tt.args)
			if !res.IsError {
				t.Fatalf("%s(%v) succeeded, want validation error", tt.tool, tt.args)
			}
			var payload map[string]string
			if err := json.Unmarshal([]byte(mcpResultText(t, res)), &payload); err != nil {
				t.Fatalf("error text is not JSON: %v", err)
			}
			if !strings.Contains(payload["error"], tt.want) {
				t.Fatalf("error %q does not contain %q", payload["error"], tt.want)
			}
			if len(api.requests()) != 0 {
				t.Fatalf("validation failure still made API requests: %+v", api.requests())
			}
		})
	}
}

func TestMCPVPSAuthFailures(t *testing.T) {
	t.Run("no credentials", func(t *testing.T) {
		srv := newMCPServer(strings.NewReader(""), io.Discard, io.Discard)
		srv.newAPI = func() (*api.Client, error) {
			return nil, errors.New("not authenticated. Run 'dalang auth' to login")
		}
		res := mcpCallTool(t, srv, "vps_list", map[string]any{})
		if !res.IsError || !strings.Contains(mcpResultText(t, res), "dalang auth") {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("expired token 401", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":"token expired"}`)
		}))
		defer srv.Close()
		client := &api.Client{BaseURL: srv.URL, Token: "expired", HTTPClient: srv.Client()}
		m := newMCPServer(strings.NewReader(""), io.Discard, io.Discard)
		m.newAPI = func() (*api.Client, error) { return client, nil }
		res := mcpCallTool(t, m, "vps_list", map[string]any{})
		if !res.IsError || !strings.Contains(mcpResultText(t, res), "Authentication expired") {
			t.Fatalf("result = %+v", res)
		}
	})

	t.Run("stored credentials are loaded and sent", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		if err := config.SaveCredentials(&config.Credentials{AccessToken: "stored-token"}); err != nil {
			t.Fatalf("SaveCredentials: %v", err)
		}
		apiServer := newMCPFakeAPI(t, nil)
		t.Setenv("DALANG_API_URL", apiServer.srv.URL)

		srv := newMCPServer(strings.NewReader(""), io.Discard, io.Discard)
		res := mcpCallTool(t, srv, "vps_list", map[string]any{})
		if res.IsError {
			t.Fatalf("vps_list with stored credentials failed: %s", mcpResultText(t, res))
		}
		reqs := apiServer.requests()
		if len(reqs) != 1 || reqs[0].auth != "Bearer stored-token" {
			t.Fatalf("requests = %+v", reqs)
		}
	})
}

func TestMCPHelpAndDispatch(t *testing.T) {
	resetGlobalFlags()
	t.Cleanup(resetGlobalFlags)

	out := captureStdout(t, func() {
		if err := cmdHelpFor("mcp"); err != nil {
			t.Fatalf("cmdHelpFor(mcp): %v", err)
		}
	})
	if !strings.Contains(out, "dalang mcp") || !strings.Contains(out, "tunnel_start") {
		t.Fatalf("mcp help output missing expected content:\n%s", out)
	}

	out = captureStdout(t, printHelp)
	if !strings.Contains(out, "mcp") || !strings.Contains(out, "MCP server over stdio") {
		t.Fatalf("top-level help does not list mcp:\n%s", out)
	}

	_ = captureStdout(t, func() {
		if err := cmdMCP([]string{"--help"}); err != nil {
			t.Fatalf("cmdMCP --help: %v", err)
		}
	})
	if err := cmdMCP([]string{"--bogus"}); err == nil {
		t.Fatal("cmdMCP --bogus should fail")
	}
}
