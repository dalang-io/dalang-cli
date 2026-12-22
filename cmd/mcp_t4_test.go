package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dalang-io/dalang-cli/internal/config"
)

type mcpT4TestResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *mcpError       `json:"error"`
}

func mcpT4TestRPC(t *testing.T, s *mcpServer, out *bytes.Buffer, req map[string]any) mcpT4TestResp {
	t.Helper()
	before := out.Len()
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	s.handleLine(append(data, '\n'))
	chunk := strings.TrimSpace(string(out.Bytes()[before:]))
	if chunk == "" {
		t.Fatalf("no response for request %s", data)
	}
	lines := strings.Split(chunk, "\n")
	if len(lines) != 1 {
		t.Fatalf("got %d response lines, want 1: %q", len(lines), chunk)
	}
	var resp mcpT4TestResp
	if err := json.Unmarshal([]byte(lines[0]), &resp); err != nil {
		t.Fatalf("response is not JSON: %q: %v", lines[0], err)
	}
	if resp.JSONRPC != "2.0" {
		t.Fatalf("response jsonrpc = %q", resp.JSONRPC)
	}
	return resp
}

func mcpT4TestTools(t *testing.T, resp mcpT4TestResp) map[string]map[string]any {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected error: %+v", resp.Error)
	}
	var payload struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &payload); err != nil {
		t.Fatalf("decode tools/list: %v (%s)", err, resp.Result)
	}
	out := make(map[string]map[string]any, len(payload.Tools))
	for _, tool := range payload.Tools {
		schema := tool.InputSchema
		out[tool.Name] = schema
	}
	return out
}

type mcpT4RecordedRequest struct {
	method         string
	path           string
	auth           string
	contentType    string
	protocolHeader string
	body           []byte
	rpc            map[string]any
}

type mcpFakeT4 struct {
	srv *httptest.Server

	mu   sync.Mutex
	reqs []mcpT4RecordedRequest
}

func newMCPFakeT4(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, req map[string]any)) *mcpFakeT4 {
	t.Helper()
	f := &mcpFakeT4{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var rpc map[string]any
		_ = json.Unmarshal(body, &rpc)
		f.mu.Lock()
		f.reqs = append(f.reqs, mcpT4RecordedRequest{
			method:         r.Method,
			path:           r.URL.Path,
			auth:           r.Header.Get("Authorization"),
			contentType:    r.Header.Get("Content-Type"),
			protocolHeader: r.Header.Get("MCP-Protocol-Version"),
			body:           body,
			rpc:            rpc,
		})
		f.mu.Unlock()
		handler(w, r, rpc)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *mcpFakeT4) url() string { return f.srv.URL + "/mcp" }

func (f *mcpFakeT4) requests() []mcpT4RecordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]mcpT4RecordedRequest, len(f.reqs))
	copy(out, f.reqs)
	return out
}

func mcpT4WriteResult(w http.ResponseWriter, id any, result any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("MCP-Protocol-Version", mcpDefaultProtocolVersion)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func mcpT4WriteError(w http.ResponseWriter, status int, id any, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   map[string]any{"code": code, "message": message},
	})
}

func mcpT4SaveToken(t *testing.T, token string, expiresAt int64) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := config.SaveCredentials(&config.Credentials{
		AccessToken: token,
		Email:       "t4@example.test",
		ExpiresAt:   expiresAt,
	}); err != nil {
		t.Fatalf("SaveCredentials: %v", err)
	}
}

func mcpT4ToolDef(name, description string) map[string]any {
	return map[string]any{
		"name":        name,
		"description": description,
		"inputSchema": map[string]any{
			"type":                 "object",
			"properties":           map[string]any{},
			"additionalProperties": false,
		},
	}
}

func TestMCPT4MergedToolsListAndCache(t *testing.T) {
	const token = "secret-t4-token"
	mcpT4SaveToken(t, token, 0)

	var (
		mu          sync.Mutex
		listCalls   int
		lastAuth    string
		lastPath    string
		lastProto   string
		lastContent string
	)
	fake := newMCPFakeT4(t, func(w http.ResponseWriter, r *http.Request, req map[string]any) {
		if req["method"] != "tools/list" {
			mcpT4WriteError(w, http.StatusBadRequest, req["id"], -32601, "unexpected method")
			return
		}
		mu.Lock()
		listCalls++
		lastAuth = r.Header.Get("Authorization")
		lastPath = r.URL.Path
		lastProto = r.Header.Get("MCP-Protocol-Version")
		lastContent = r.Header.Get("Content-Type")
		mu.Unlock()
		mcpT4WriteResult(w, req["id"], map[string]any{
			"tools": []any{
				mcpT4ToolDef("bucket_list", "List buckets"),
				mcpT4ToolDef("object_list", "List objects"),
				mcpT4ToolDef("tunnel_list", "Conflicting local name"),
			},
		})
	})
	t.Setenv("T4_MCP_URL", fake.url())

	var out, errOut bytes.Buffer
	srv := newMCPServer(strings.NewReader(""), &out, &errOut)

	resp := mcpT4TestRPC(t, srv, &out, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
	})
	tools := mcpT4TestTools(t, resp)

	for _, want := range []string{
		"tunnel_start", "tunnel_list", "vps_list",
		"bucket_list", "object_list",
	} {
		if _, ok := tools[want]; !ok {
			t.Errorf("merged tools/list missing %q", want)
		}
	}
	for name, schema := range tools {
		if schema["type"] != "object" {
			t.Errorf("tool %q has non-object inputSchema: %v", name, schema)
		}
	}
	// The local tool wins over the T4 tool with the same name.
	var dupes int
	var listResp struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(resp.Result, &listResp); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	for _, tool := range listResp.Tools {
		if tool.Name == "tunnel_list" {
			dupes++
		}
	}
	if dupes != 1 {
		t.Fatalf("tunnel_list appears %d times, want 1", dupes)
	}

	mu.Lock()
	if listCalls != 1 {
		t.Fatalf("T4 tools/list calls = %d, want 1", listCalls)
	}
	if lastAuth != "Bearer "+token {
		t.Fatalf("T4 Authorization = %q, want Bearer token", lastAuth)
	}
	if lastPath != "/mcp" {
		t.Fatalf("T4 request path = %q, want /mcp", lastPath)
	}
	if lastProto != mcpDefaultProtocolVersion {
		t.Fatalf("MCP-Protocol-Version = %q", lastProto)
	}
	if !strings.HasPrefix(lastContent, "application/json") {
		t.Fatalf("Content-Type = %q", lastContent)
	}
	mu.Unlock()

	// A second tools/list within the TTL reuses the cached catalog.
	mcpT4TestRPC(t, srv, &out, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/list",
	})
	mu.Lock()
	if listCalls != 1 {
		t.Fatalf("T4 tools/list calls after cached list = %d, want 1", listCalls)
	}
	mu.Unlock()

	if strings.Contains(errOut.String(), token) {
		t.Fatalf("stderr leaked access token: %q", errOut.String())
	}
}

func TestMCPT4UsesRefreshedToken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := config.SaveCredentials(&config.Credentials{
		AccessToken:  "old-token",
		RefreshToken: "refresh-token",
		Email:        "t4@example.test",
		ExpiresAt:    time.Now().Add(1 * time.Hour).Unix(),
	}); err != nil {
		t.Fatalf("SaveCredentials: %v", err)
	}

	var (
		mu         sync.Mutex
		refreshHit bool
		t4Auth     string
	)
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cli/auth/refresh" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer old-token" {
			t.Errorf("refresh Authorization = %q", got)
		}
		mu.Lock()
		refreshHit = true
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"success":true,"data":{"access_token":"fresh-token","refresh_token":"refresh-token","email":"t4@example.test","expires_in":3600}}`)
	}))
	t.Cleanup(apiSrv.Close)
	t.Setenv("DALANG_API_URL", apiSrv.URL)

	fake := newMCPFakeT4(t, func(w http.ResponseWriter, r *http.Request, req map[string]any) {
		if req["method"] != "tools/list" {
			mcpT4WriteError(w, http.StatusBadRequest, req["id"], -32601, "unexpected method")
			return
		}
		mu.Lock()
		t4Auth = r.Header.Get("Authorization")
		mu.Unlock()
		mcpT4WriteResult(w, req["id"], map[string]any{"tools": []any{mcpT4ToolDef("bucket_list", "List buckets")}})
	})
	t.Setenv("T4_MCP_URL", fake.url())

	var out, errOut bytes.Buffer
	srv := newMCPServer(strings.NewReader(""), &out, &errOut)
	resp := mcpT4TestRPC(t, srv, &out, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
	})
	tools := mcpT4TestTools(t, resp)
	if _, ok := tools["bucket_list"]; !ok {
		t.Fatalf("tools/list missing bucket_list: %v", tools)
	}

	mu.Lock()
	defer mu.Unlock()
	if !refreshHit {
		t.Fatal("near-expiry credentials did not trigger /cli/auth/refresh")
	}
	if t4Auth != "Bearer fresh-token" {
		t.Fatalf("T4 Authorization = %q, want refreshed token", t4Auth)
	}
	creds, err := config.LoadCredentials()
	if err != nil {
		t.Fatalf("LoadCredentials: %v", err)
	}
	if creds.AccessToken != "fresh-token" {
		t.Fatalf("stored access token = %q, want fresh-token", creds.AccessToken)
	}
}

func TestMCPT4ToolsCallLocalAndRemote(t *testing.T) {
	const token = "call-token"
	mcpT4SaveToken(t, token, 0)

	var (
		mu         sync.Mutex
		callNames  []string
		objectArgs map[string]any
	)
	fake := newMCPFakeT4(t, func(w http.ResponseWriter, r *http.Request, req map[string]any) {
		switch req["method"] {
		case "tools/list":
			mcpT4WriteResult(w, req["id"], map[string]any{
				"tools": []any{
					mcpT4ToolDef("object_list", "List objects"),
					mcpT4ToolDef("share_create", "Create a share"),
					mcpT4ToolDef("explode", "Always fails remotely"),
				},
			})
		case "tools/call":
			params, _ := req["params"].(map[string]any)
			name, _ := params["name"].(string)
			mu.Lock()
			callNames = append(callNames, name)
			if name == "object_list" {
				objectArgs, _ = params["arguments"].(map[string]any)
			}
			mu.Unlock()
			switch name {
			case "object_list":
				mcpT4WriteResult(w, req["id"], map[string]any{
					"content":           []any{map[string]any{"type": "text", "text": `{"objects":["a.txt"]}`}},
					"isError":           false,
					"structuredContent": map[string]any{"objects": []any{"a.txt"}},
				})
			case "share_create":
				mcpT4WriteResult(w, req["id"], map[string]any{
					"content": []any{map[string]any{"type": "text", "text": "quota exceeded"}},
					"isError": true,
				})
			case "explode":
				mcpT4WriteError(w, http.StatusOK, req["id"], -32602, "remote refused")
			default:
				mcpT4WriteError(w, http.StatusOK, req["id"], -32602, "Unknown tool: "+name)
			}
		default:
			mcpT4WriteError(w, http.StatusBadRequest, req["id"], -32601, "unexpected method")
		}
	})
	t.Setenv("T4_MCP_URL", fake.url())

	var out, errOut bytes.Buffer
	srv := newMCPServer(strings.NewReader(""), &out, &errOut)

	// Populate the catalog so unknown names can be rejected locally.
	listResp := mcpT4TestRPC(t, srv, &out, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
	})
	mcpT4TestTools(t, listResp)
	afterList := len(fake.requests())

	// Local tool stays in-process and makes no T4 call.
	localResp := mcpT4TestRPC(t, srv, &out, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "tunnel_list", "arguments": map[string]any{}},
	})
	if localResp.Error != nil {
		t.Fatalf("local tunnel_list error: %+v", localResp.Error)
	}
	var localCall mcpToolCallResult
	if err := json.Unmarshal(localResp.Result, &localCall); err != nil {
		t.Fatalf("decode local result: %v", err)
	}
	if localCall.IsError || strings.TrimSpace(mcpResultText(t, localCall)) != "[]" {
		t.Fatalf("local tunnel_list result = %+v", localCall)
	}
	if got := len(fake.requests()); got != afterList {
		t.Fatalf("local tool call made T4 requests: %d -> %d", afterList, got)
	}

	// Remote tool call is proxied with arguments and its full result preserved.
	remoteResp := mcpT4TestRPC(t, srv, &out, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{
			"name":      "object_list",
			"arguments": map[string]any{"bucket": "test-bucket", "prefix": "a/"},
		},
	})
	if remoteResp.Error != nil {
		t.Fatalf("remote object_list error: %+v", remoteResp.Error)
	}
	var remoteRaw map[string]any
	if err := json.Unmarshal(remoteResp.Result, &remoteRaw); err != nil {
		t.Fatalf("decode remote result: %v", err)
	}
	content, _ := remoteRaw["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("remote result content = %#v", remoteRaw)
	}
	first, _ := content[0].(map[string]any)
	if first["text"] != `{"objects":["a.txt"]}` {
		t.Fatalf("remote result text = %#v", first["text"])
	}
	if _, ok := remoteRaw["structuredContent"]; !ok {
		t.Fatalf("remote result lost structuredContent: %#v", remoteRaw)
	}

	mu.Lock()
	if len(callNames) != 1 || callNames[0] != "object_list" {
		t.Fatalf("T4 tools/call names = %v", callNames)
	}
	if objectArgs["bucket"] != "test-bucket" || objectArgs["prefix"] != "a/" {
		t.Fatalf("T4 tools/call arguments = %#v", objectArgs)
	}
	mu.Unlock()

	// T4 tool-level failure (isError: true) is forwarded as a result.
	shareResp := mcpT4TestRPC(t, srv, &out, map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{"name": "share_create", "arguments": map[string]any{"bucket": "b"}},
	})
	if shareResp.Error != nil {
		t.Fatalf("share_create returned JSON-RPC error: %+v", shareResp.Error)
	}
	var shareCall mcpToolCallResult
	if err := json.Unmarshal(shareResp.Result, &shareCall); err != nil {
		t.Fatalf("decode share_create: %v", err)
	}
	if !shareCall.IsError || mcpResultText(t, shareCall) != "quota exceeded" {
		t.Fatalf("share_create result = %+v", shareCall)
	}

	// T4 JSON-RPC errors are forwarded with their code and message.
	explodeResp := mcpT4TestRPC(t, srv, &out, map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "tools/call",
		"params": map[string]any{"name": "explode", "arguments": map[string]any{}},
	})
	if explodeResp.Error == nil || explodeResp.Error.Code != -32602 || explodeResp.Error.Message != "remote refused" {
		t.Fatalf("explode error = %+v", explodeResp.Error)
	}

	// Unknown tool is rejected cleanly using the fresh catalog, without T4.
	beforeUnknown := len(fake.requests())
	unknownResp := mcpT4TestRPC(t, srv, &out, map[string]any{
		"jsonrpc": "2.0", "id": 6, "method": "tools/call",
		"params": map[string]any{"name": "nope", "arguments": map[string]any{}},
	})
	if unknownResp.Error == nil || unknownResp.Error.Code != -32602 || !strings.Contains(unknownResp.Error.Message, "unknown tool: nope") {
		t.Fatalf("unknown tool error = %+v", unknownResp.Error)
	}
	if got := len(fake.requests()); got != beforeUnknown {
		t.Fatalf("unknown tool was still proxied to T4: %d -> %d", beforeUnknown, got)
	}

	// Invalid remote arguments are rejected before proxying.
	badArgsResp := mcpT4TestRPC(t, srv, &out, map[string]any{
		"jsonrpc": "2.0", "id": 7, "method": "tools/call",
		"params": map[string]any{"name": "object_list", "arguments": []any{1, 2}},
	})
	if badArgsResp.Error == nil || badArgsResp.Error.Code != -32602 {
		t.Fatalf("invalid arguments error = %+v", badArgsResp.Error)
	}

	for _, rec := range fake.requests() {
		if rec.auth != "Bearer "+token {
			t.Fatalf("T4 request %s had Authorization %q", rec.rpc["method"], rec.auth)
		}
	}
	if strings.Contains(errOut.String(), token) {
		t.Fatalf("stderr leaked token: %q", errOut.String())
	}
}

func TestMCPT4RemoteFailureFallback(t *testing.T) {
	t.Run("unauthorized tools/list keeps local tools", func(t *testing.T) {
		const token = "unauthorized-token"
		mcpT4SaveToken(t, token, 0)
		fake := newMCPFakeT4(t, func(w http.ResponseWriter, r *http.Request, req map[string]any) {
			mcpT4WriteError(w, http.StatusUnauthorized, nil, -32001, "unauthorized")
		})
		t.Setenv("T4_MCP_URL", fake.url())

		var out, errOut bytes.Buffer
		srv := newMCPServer(strings.NewReader(""), &out, &errOut)
		resp := mcpT4TestRPC(t, srv, &out, map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/list",
		})
		tools := mcpT4TestTools(t, resp)
		if _, ok := tools["bucket_list"]; ok {
			t.Fatal("unauthorized T4 still exposed remote tools")
		}
		for _, want := range []string{"tunnel_start", "tunnel_list", "vps_list"} {
			if _, ok := tools[want]; !ok {
				t.Errorf("local tool %q missing after T4 failure", want)
			}
		}
		if !strings.Contains(errOut.String(), "T4 tools unavailable") {
			t.Fatalf("expected T4 warning on stderr, got %q", errOut.String())
		}
		if strings.Contains(errOut.String(), token) {
			t.Fatalf("stderr leaked token: %q", errOut.String())
		}

		// Local calls still work after the T4 failure.
		localResp := mcpT4TestRPC(t, srv, &out, map[string]any{
			"jsonrpc": "2.0", "id": 2, "method": "tools/call",
			"params": map[string]any{"name": "tunnel_list", "arguments": map[string]any{}},
		})
		if localResp.Error != nil {
			t.Fatalf("local tool failed after T4 failure: %+v", localResp.Error)
		}

		// A remote call forwards T4's authorization error.
		remoteResp := mcpT4TestRPC(t, srv, &out, map[string]any{
			"jsonrpc": "2.0", "id": 3, "method": "tools/call",
			"params": map[string]any{"name": "bucket_list", "arguments": map[string]any{}},
		})
		if remoteResp.Error == nil || remoteResp.Error.Code != -32001 || remoteResp.Error.Message != "unauthorized" {
			t.Fatalf("remote unauthorized error = %+v", remoteResp.Error)
		}
	})

	t.Run("unreachable T4 keeps local tools and maps call failure", func(t *testing.T) {
		const token = "unreachable-token"
		mcpT4SaveToken(t, token, 0)
		dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		deadURL := dead.URL + "/mcp"
		dead.Close()
		t.Setenv("T4_MCP_URL", deadURL)

		var out, errOut bytes.Buffer
		srv := newMCPServer(strings.NewReader(""), &out, &errOut)
		resp := mcpT4TestRPC(t, srv, &out, map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/list",
		})
		tools := mcpT4TestTools(t, resp)
		if _, ok := tools["tunnel_start"]; !ok {
			t.Fatal("local tools missing when T4 is unreachable")
		}
		if !strings.Contains(errOut.String(), "T4 tools unavailable") {
			t.Fatalf("expected T4 warning on stderr, got %q", errOut.String())
		}

		remoteResp := mcpT4TestRPC(t, srv, &out, map[string]any{
			"jsonrpc": "2.0", "id": 2, "method": "tools/call",
			"params": map[string]any{"name": "object_list", "arguments": map[string]any{"bucket": "b"}},
		})
		if remoteResp.Error == nil || remoteResp.Error.Code != -32603 || !strings.Contains(remoteResp.Error.Message, "T4 MCP request failed") {
			t.Fatalf("unreachable tools/call error = %+v", remoteResp.Error)
		}
		if strings.Contains(errOut.String(), token) || strings.Contains(remoteResp.Error.Message, token) {
			t.Fatalf("token leaked on unreachable T4 path")
		}
	})

	t.Run("missing credentials keeps local tools", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		fake := newMCPFakeT4(t, func(w http.ResponseWriter, r *http.Request, req map[string]any) {
			mcpT4WriteResult(w, req["id"], map[string]any{"tools": []any{mcpT4ToolDef("bucket_list", "List buckets")}})
		})
		t.Setenv("T4_MCP_URL", fake.url())

		var out, errOut bytes.Buffer
		srv := newMCPServer(strings.NewReader(""), &out, &errOut)
		resp := mcpT4TestRPC(t, srv, &out, map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/list",
		})
		tools := mcpT4TestTools(t, resp)
		if _, ok := tools["tunnel_start"]; !ok {
			t.Fatal("local tools missing without credentials")
		}
		if _, ok := tools["bucket_list"]; ok {
			t.Fatal("remote tools exposed without credentials")
		}
		if len(fake.requests()) != 0 {
			t.Fatalf("T4 was contacted without credentials: %+v", fake.requests())
		}
		if !strings.Contains(errOut.String(), "T4 tools unavailable") {
			t.Fatalf("expected T4 warning on stderr, got %q", errOut.String())
		}
	})
}
