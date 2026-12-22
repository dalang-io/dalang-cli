package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dalang-io/dalang-cli/internal/api"
)

const (
	defaultT4MCPURL = "https://t4.dalang.io/mcp"
	// mcpT4ToolsTTL is how long a fetched T4 tools/list is reused. Tool calls
	// to unknown names are validated against this catalog when it is fresh.
	mcpT4ToolsTTL = 5 * time.Minute
	// mcpT4RequestTimeout bounds a single T4 HTTP request. Object transfers are
	// capped by T4; this keeps slow networks usable without hanging forever.
	mcpT4RequestTimeout = 90 * time.Second
)

// mcpT4Tool is a tool definition as returned by T4's tools/list.
type mcpT4Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// mcpT4Proxy caches T4's tool catalog so tools/list does not hit the hosted
// server on every request. It never stores the access token.
type mcpT4Proxy struct {
	mu        sync.Mutex
	tools     []mcpT4Tool
	names     map[string]bool
	fetchedAt time.Time
	ttl       time.Duration
}

func newMCPT4Proxy() *mcpT4Proxy {
	return &mcpT4Proxy{ttl: mcpT4ToolsTTL}
}

// mcpT4DefaultToolNames is the hosted T4 MCP contract. It is used to reject
// unknown names before a catalog is cached (or when the catalog is unavailable).
var mcpT4DefaultToolNames = map[string]bool{
	"bucket_list":     true,
	"bucket_create":   true,
	"object_list":     true,
	"object_upload":   true,
	"object_download": true,
	"object_delete":   true,
	"object_presign":  true,
	"share_create":    true,
	"share_list":      true,
	"share_revoke":    true,
}

// knownTool reports whether name belongs to T4, preferring a fresh fetched
// catalog and falling back to the documented T4 tool set.
func (p *mcpT4Proxy) knownTool(name string) bool {
	if known, available := p.cachedHas(name); available {
		return known
	}
	return mcpT4DefaultToolNames[name]
}

func t4MCPEndpoint() string {
	if u := strings.TrimSpace(os.Getenv("T4_MCP_URL")); u != "" {
		return u
	}
	return defaultT4MCPURL
}

func (p *mcpT4Proxy) freshTools(now time.Time) ([]mcpT4Tool, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fetchedAt.IsZero() || now.Sub(p.fetchedAt) >= p.ttl {
		return nil, false
	}
	out := make([]mcpT4Tool, len(p.tools))
	copy(out, p.tools)
	return out, true
}

// cachedHas reports whether the cached catalog is fresh and whether it contains
// name. available is false when the catalog must be fetched (or is unavailable).
func (p *mcpT4Proxy) cachedHas(name string) (known, available bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fetchedAt.IsZero() || time.Since(p.fetchedAt) >= p.ttl {
		return false, false
	}
	return p.names[name], true
}

func (p *mcpT4Proxy) store(tools []mcpT4Tool) {
	names := make(map[string]bool, len(tools))
	for _, t := range tools {
		if t.Name != "" {
			names[t.Name] = true
		}
	}
	p.mu.Lock()
	p.tools = tools
	p.names = names
	p.fetchedAt = time.Now()
	p.mu.Unlock()
}

// t4Client obtains an authenticated API client through the normal Dalang
// credentials path, including proactive refresh of near-expiry tokens.
func (s *mcpServer) t4Client() (*api.Client, error) {
	if s.newAPI == nil {
		return nil, errors.New("T4 MCP: no API client configured")
	}
	c, err := s.newAPI()
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, errors.New("T4 MCP: no API client configured")
	}
	if c.Token == "" {
		return nil, errors.New("not authenticated. Run 'dalang auth' to login")
	}
	return c, nil
}

func (s *mcpServer) t4HTTPClient(c *api.Client) *http.Client {
	if c.HTTPClient == nil {
		return &http.Client{Timeout: mcpT4RequestTimeout}
	}
	if c.HTTPClient.Timeout >= mcpT4RequestTimeout {
		return c.HTTPClient
	}
	clone := *c.HTTPClient
	clone.Timeout = mcpT4RequestTimeout
	return &clone
}

type mcpT4RPCRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// t4RPC posts one JSON-RPC request to the hosted T4 MCP. A JSON-RPC error in
// the response is returned as rpcErr; transport/HTTP/decoding failures are
// returned as err. No error message contains the Authorization header.
func (s *mcpServer) t4RPC(c *api.Client, method string, params any) (json.RawMessage, *mcpError, error) {
	payload, err := json.Marshal(mcpT4RPCRequest{
		JSONRPC: "2.0",
		ID:      1,
		Method:  method,
		Params:  params,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("encode T4 MCP request: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), mcpT4RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t4MCPEndpoint(), bytes.NewReader(payload))
	if err != nil {
		return nil, nil, fmt.Errorf("create T4 MCP request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "dalang-cli/1.0")
	req.Header.Set("MCP-Protocol-Version", mcpDefaultProtocolVersion)
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}

	resp, err := s.t4HTTPClient(c).Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("T4 MCP request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("read T4 MCP response: %w", err)
	}

	var rpc struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   *mcpError       `json:"error"`
	}
	parseErr := json.Unmarshal(body, &rpc)
	if parseErr == nil && rpc.Error != nil {
		return nil, rpc.Error, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 300 {
			msg = msg[:300] + "..."
		}
		if msg == "" {
			msg = resp.Status
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, nil, fmt.Errorf("T4 MCP authentication failed (HTTP %d): %s", resp.StatusCode, msg)
		}
		return nil, nil, fmt.Errorf("T4 MCP HTTP %d: %s", resp.StatusCode, msg)
	}
	if parseErr != nil {
		return nil, nil, fmt.Errorf("T4 MCP returned invalid JSON: %w", parseErr)
	}
	if len(rpc.Result) == 0 || string(rpc.Result) == "null" {
		return nil, nil, errors.New("T4 MCP returned an empty result")
	}
	return rpc.Result, nil, nil
}

// t4Tools returns T4's tool definitions, using the short-lived cache when
// fresh. Failures are logged to stderr and yield nil so local tools still work.
func (s *mcpServer) t4Tools() []mcpT4Tool {
	if s.t4 == nil {
		return nil
	}
	if tools, ok := s.t4.freshTools(time.Now()); ok {
		return tools
	}
	c, err := s.t4Client()
	if err != nil {
		s.logf("mcp: T4 tools unavailable: %v", err)
		return nil
	}
	result, rpcErr, err := s.t4RPC(c, "tools/list", map[string]any{})
	if err != nil {
		s.logf("mcp: T4 tools unavailable: %v", err)
		return nil
	}
	if rpcErr != nil {
		s.logf("mcp: T4 tools unavailable: %s", rpcErr.Message)
		return nil
	}
	var payload struct {
		Tools []mcpT4Tool `json:"tools"`
	}
	if err := json.Unmarshal(result, &payload); err != nil {
		s.logf("mcp: T4 tools/list returned invalid tools: %v", err)
		return nil
	}
	tools := make([]mcpT4Tool, 0, len(payload.Tools))
	for _, t := range payload.Tools {
		t.Name = strings.TrimSpace(t.Name)
		if t.Name == "" {
			continue
		}
		if t.InputSchema == nil {
			t.InputSchema = mcpObjectSchema(map[string]any{})
		}
		tools = append(tools, t)
	}
	s.t4.store(tools)
	return tools
}

func (s *mcpServer) callT4Tool(id json.RawMessage, name string, args map[string]any) {
	c, err := s.t4Client()
	if err != nil {
		s.respondError(id, -32603, err.Error())
		return
	}
	result, rpcErr, err := s.t4RPC(c, "tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	})
	if err != nil {
		s.respondError(id, -32603, err.Error())
		return
	}
	if rpcErr != nil {
		if rpcErr.Code == 0 {
			rpcErr.Code = -32603
		}
		if len(id) == 0 {
			id = json.RawMessage("null")
		}
		s.writeJSON(mcpResponse{JSONRPC: "2.0", ID: id, Error: rpcErr})
		return
	}
	s.respond(id, result)
}
