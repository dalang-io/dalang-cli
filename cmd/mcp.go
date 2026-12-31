package cmd

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"

	"github.com/dalang-io/dalang-cli/internal/api"
	"github.com/dalang-io/dalang-cli/internal/tunnel"
)

// MCP protocol versions this server accepts in `initialize`. The server echoes
// whichever version the client asked for when it is in this set; otherwise it
// answers with the newest version it speaks and lets the client decide.
var mcpSupportedVersions = []string{
	"2024-11-05",
	"2025-03-26",
	"2025-06-18",
	"2025-11-25",
	"2026-07-28",
}

const mcpDefaultProtocolVersion = "2025-06-18"

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type mcpResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *mcpError       `json:"error,omitempty"`
}

type mcpTool struct {
	Name        string
	Description string
	InputSchema map[string]any
	Handler     func(args map[string]any) (any, error)
}

type mcpTextContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpToolCallResult struct {
	Content []mcpTextContent `json:"content"`
	IsError bool             `json:"isError,omitempty"`
}

type mcpServer struct {
	in     io.Reader
	out    io.Writer
	errOut io.Writer

	writeMu sync.Mutex
	logMu   sync.Mutex

	tunnels *mcpTunnelManager
	newAPI  func() (*api.Client, error)
	t4      *mcpT4Proxy

	tools []mcpTool
	index map[string]int
}

func newMCPServer(in io.Reader, out, errOut io.Writer) *mcpServer {
	s := &mcpServer{
		in:     in,
		out:    out,
		errOut: errOut,
		newAPI: api.NewAuthenticatedClient,
	}
	s.tunnels = newMCPTunnelManager(errOut, tunnel.New)
	s.t4 = newMCPT4Proxy()
	s.tools = s.buildTools()
	s.tools = append(s.tools, s.microvmTools()...)
	s.index = make(map[string]int, len(s.tools))
	for i, t := range s.tools {
		s.index[t.Name] = i
	}
	return s
}

func (s *mcpServer) logf(format string, args ...any) {
	if s.errOut == nil {
		return
	}
	s.logMu.Lock()
	defer s.logMu.Unlock()
	fmt.Fprintf(s.errOut, format+"\n", args...)
}

// Serve reads newline-delimited JSON-RPC from stdin until EOF or ctx is
// cancelled, then stops every managed tunnel. stdout carries protocol JSON
// only; all diagnostics go to stderr.
func (s *mcpServer) Serve(ctx context.Context) error {
	lines := make(chan []byte)
	readErr := make(chan error, 1)
	go func() {
		r := bufio.NewReaderSize(s.in, 64*1024)
		for {
			line, err := r.ReadBytes('\n')
			if len(line) > 0 {
				select {
				case lines <- line:
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				readErr <- err
				close(lines)
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return s.tunnels.shutdown()
		case line, ok := <-lines:
			if !ok {
				err := <-readErr
				if err != nil && !errors.Is(err, io.EOF) {
					s.logf("mcp: stdin read error: %v", err)
				}
				return s.tunnels.shutdown()
			}
			s.handleLine(line)
		}
	}
}

func (s *mcpServer) handleLine(line []byte) {
	var req mcpRequest
	if err := json.Unmarshal(line, &req); err != nil {
		s.respondError(json.RawMessage("null"), -32700, "parse error: "+err.Error())
		return
	}
	notification := len(req.ID) == 0

	switch req.Method {
	case "initialize":
		s.handleInitialize(req)
	case "ping":
		if !notification {
			s.respond(req.ID, map[string]any{})
		}
	case "tools/list":
		s.handleToolsList(req)
	case "tools/call":
		s.handleToolsCall(req)
	default:
		if notification {
			return // notifications/initialized and other notifications need no reply
		}
		s.respondError(req.ID, -32601, fmt.Sprintf("method not found: %s", req.Method))
	}
}

func (s *mcpServer) handleInitialize(req mcpRequest) {
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(req.Params, &params)

	version := mcpNegotiateVersion(params.ProtocolVersion)
	ver := Version
	if ver == "" {
		ver = "dev"
	}
	result := map[string]any{
		"protocolVersion": version,
		"capabilities": map[string]any{
			"tools": map[string]any{"listChanged": false},
		},
		"serverInfo": map[string]any{
			"name":    "dalang",
			"version": ver,
		},
		"instructions": "Tools for managing Dalang VPS instances, MicroVM BloodOS instances, quick HTTP tunnels and T4 object storage. Tunnel tools run in-process and stay alive across tool calls until stopped or the server exits. VPS, MicroVM and T4 tools use the existing ~/.dalang login; T4 tools are proxied to the hosted T4 MCP server.",
	}
	if len(req.ID) > 0 {
		s.respond(req.ID, result)
	}
}

func mcpNegotiateVersion(requested string) string {
	for _, v := range mcpSupportedVersions {
		if requested == v {
			return v
		}
	}
	if requested == "" {
		return mcpDefaultProtocolVersion
	}
	return mcpSupportedVersions[len(mcpSupportedVersions)-1]
}

func (s *mcpServer) handleToolsList(req mcpRequest) {
	tools := make([]map[string]any, 0, len(s.tools))
	for _, t := range s.tools {
		tools = append(tools, map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"inputSchema": t.InputSchema,
		})
	}
	for _, t := range s.t4Tools() {
		if _, local := s.index[t.Name]; local {
			continue
		}
		tools = append(tools, map[string]any{
			"name":        t.Name,
			"description": t.Description,
			"inputSchema": t.InputSchema,
		})
	}
	if len(req.ID) > 0 {
		s.respond(req.ID, map[string]any{"tools": tools})
	}
}

func (s *mcpServer) handleToolsCall(req mcpRequest) {
	if len(req.ID) == 0 {
		return
	}
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		s.respondError(req.ID, -32602, "invalid params: "+err.Error())
		return
	}
	idx, ok := s.index[params.Name]
	if !ok {
		if strings.TrimSpace(params.Name) == "" || s.t4 == nil || !s.t4.knownTool(params.Name) {
			s.respondError(req.ID, -32602, fmt.Sprintf("unknown tool: %s", params.Name))
			return
		}
		args := map[string]any{}
		if len(params.Arguments) > 0 && string(params.Arguments) != "null" {
			if err := json.Unmarshal(params.Arguments, &args); err != nil {
				s.respondError(req.ID, -32602, "invalid arguments: "+err.Error())
				return
			}
		}
		s.callT4Tool(req.ID, params.Name, args)
		return
	}
	args := map[string]any{}
	if len(params.Arguments) > 0 && string(params.Arguments) != "null" {
		if err := json.Unmarshal(params.Arguments, &args); err != nil {
			s.respondError(req.ID, -32602, "invalid arguments: "+err.Error())
			return
		}
	}

	s.respond(req.ID, s.runTool(s.tools[idx], args))
}

func (s *mcpServer) runTool(tool mcpTool, args map[string]any) mcpToolCallResult {
	result, err := tool.Handler(args)
	if err != nil {
		payload, _ := json.Marshal(map[string]string{"error": err.Error()})
		return mcpToolCallResult{
			Content: []mcpTextContent{{Type: "text", Text: string(payload)}},
			IsError: true,
		}
	}
	text, err := formatToolResult(result)
	if err != nil {
		payload, _ := json.Marshal(map[string]string{"error": err.Error()})
		return mcpToolCallResult{
			Content: []mcpTextContent{{Type: "text", Text: string(payload)}},
			IsError: true,
		}
	}
	return mcpToolCallResult{
		Content: []mcpTextContent{{Type: "text", Text: text}},
	}
}

func formatToolResult(v any) (string, error) {
	if v == nil {
		return "null", nil
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode tool result: %w", err)
	}
	return string(data), nil
}

func (s *mcpServer) respond(id json.RawMessage, result any) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	s.writeJSON(mcpResponse{JSONRPC: "2.0", ID: id, Result: result})
}

func (s *mcpServer) respondError(id json.RawMessage, code int, message string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	s.writeJSON(mcpResponse{JSONRPC: "2.0", ID: id, Error: &mcpError{Code: code, Message: message}})
}

func (s *mcpServer) writeJSON(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		s.logf("mcp: failed to encode response: %v", err)
		return
	}
	data = append(data, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.out.Write(data); err != nil {
		s.logf("mcp: failed to write response: %v", err)
	}
}

func cmdMCP(args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "--help", "-h", "help":
			printMCPHelp()
			return nil
		default:
			return fmt.Errorf("unknown option %q (run 'dalang help mcp')", args[0])
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), tunnelStopSignals()...)
	defer stop()

	srv := newMCPServer(os.Stdin, os.Stdout, os.Stderr)
	return srv.Serve(ctx)
}

func printMCPHelp() {
	fmt.Printf(`%sdalang mcp%s - Run a Model Context Protocol server over stdio

%sUSAGE:%s
    dalang mcp

%sDESCRIPTION:%s
    Starts an MCP server speaking newline-delimited JSON-RPC 2.0 on stdin/stdout.
    MCP clients (Hermes, Claude Desktop, Command, etc.) can launch it directly:

        command: /path/to/dalang
        args: ["mcp"]

    No extra login step is needed: VPS and T4 object-storage tools reuse
    ~/.dalang/credentials from 'dalang auth', and tunnels reuse that login when
    valid (falling back to an anonymous tunnel if the saved login has expired).
    T4 tools are fetched from https://t4.dalang.io/mcp (override with T4_MCP_URL)
    and are omitted with a stderr warning when T4 is unreachable.

    stdout is reserved for MCP protocol messages; diagnostics go to stderr.

%sTOOLS:%s
    Tunnels (in-process, survive between tool calls):
      tunnel_start           Start a quick tunnel; returns id, url, label
      tunnel_list            List managed tunnels and their request counts
      tunnel_stop            Stop a managed tunnel by id

    VPS:
      vps_list               List your VPS instances
      vps_get                Get VPS details
      vps_usage              Get VPS resource usage
      vps_action             start, stop, restart or retry a VPS
      vps_rename             Change a VPS display name
      vps_exec               Run a command in the VPS session
      vps_file_list          List files on a VPS
      vps_snapshots_list     List snapshots
      vps_snapshot_create    Create a named snapshot
      vps_snapshot_delete    Delete a snapshot
      vps_backup_list        List backups
      vps_backup_start       Start a backup

    T4 object storage (proxied to the hosted T4 MCP with your Dalang login):
      bucket_list, bucket_create, object_list, object_upload, object_download,
      object_delete, object_presign, share_create, share_list, share_revoke

    Destructive/paid operations (delete, order, upgrade) are intentionally not
    exposed on VPS tools.

%sEXAMPLES:%s
    # Point an MCP client at this binary
    {"command": "/usr/local/bin/dalang", "args": ["mcp"]}

    # Inspect the server manually
    echo '{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}' | dalang mcp
`,
		colorCyan, colorReset,
		colorYellow, colorReset,
		colorYellow, colorReset,
		colorYellow, colorReset,
		colorYellow, colorReset,
	)
}

// mcpStringArg returns a trimmed string argument. When required is true and it
// is missing or empty, a helpful error names the argument.
func mcpStringArg(args map[string]any, key string, required bool) (string, error) {
	v, ok := args[key]
	if !ok || v == nil {
		if required {
			return "", fmt.Errorf("missing required argument %q", key)
		}
		return "", nil
	}
	str, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("argument %q must be a string", key)
	}
	if required && str == "" {
		return "", fmt.Errorf("argument %q must not be empty", key)
	}
	return str, nil
}
