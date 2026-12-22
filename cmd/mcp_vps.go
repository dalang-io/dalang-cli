package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dalang-io/dalang-cli/internal/api"
)

type vpsSummary struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Status      string `json:"status"`
	IPv4Public  string `json:"ipv4_public"`
	Region      string `json:"region"`
	VCPU        int    `json:"vcpu"`
	RAM         int    `json:"ram"`
	Storage     int    `json:"storage"`
	Price       int    `json:"price"`
	ExpiredAt   string `json:"expired_at"`
}

func mcpObjectSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func mcpStringProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func (s *mcpServer) buildTools() []mcpTool {
	return []mcpTool{
		{
			Name:        "tunnel_start",
			Description: "Start a quick HTTP tunnel exposing a local URL on a public HTTPS address. The tunnel stays running after this call returns until tunnel_stop or server exit. Use tunnel_list to inspect it.",
			InputSchema: mcpObjectSchema(map[string]any{
				"local_url":  mcpStringProp("Local address to expose, e.g. http://localhost:8000 or 8000"),
				"subdomain":  mcpStringProp("Optional label to reclaim an address this machine held earlier (for example kucing-makan-ikan)"),
				"server_url": mcpStringProp("Optional tunnel control endpoint override; defaults to tunnel.trydalang.io"),
			}, "local_url"),
			Handler: s.tunnels.start,
		},
		{
			Name:        "tunnel_list",
			Description: "List tunnels managed by this MCP server: id, public URL, label, local URL, connection state and request count.",
			InputSchema: mcpObjectSchema(map[string]any{}),
			Handler: func(args map[string]any) (any, error) {
				return s.tunnels.list(), nil
			},
		},
		{
			Name:        "tunnel_stop",
			Description: "Stop a tunnel started by tunnel_start.",
			InputSchema: mcpObjectSchema(map[string]any{
				"id": mcpStringProp("Tunnel id returned by tunnel_start or tunnel_list"),
			}, "id"),
			Handler: func(args map[string]any) (any, error) {
				id, err := mcpStringArg(args, "id", true)
				if err != nil {
					return nil, err
				}
				return s.tunnels.stopByID(id)
			},
		},
		{
			Name:        "vps_list",
			Description: "List the VPS instances owned by the authenticated Dalang account.",
			InputSchema: mcpObjectSchema(map[string]any{}),
			Handler:     s.toolVPSList,
		},
		{
			Name:        "vps_get",
			Description: "Get details for one VPS by name, display name or id.",
			InputSchema: mcpObjectSchema(map[string]any{
				"vps": mcpStringProp("VPS name, display name or id"),
			}, "vps"),
			Handler: s.toolVPSGet,
		},
		{
			Name:        "vps_usage",
			Description: "Get current resource usage (CPU, memory, disk, bandwidth) for a VPS.",
			InputSchema: mcpObjectSchema(map[string]any{
				"vps": mcpStringProp("VPS name, display name or id"),
			}, "vps"),
			Handler: s.toolVPSUsage,
		},
		{
			Name:        "vps_action",
			Description: "Run a power action on a VPS: start, stop, restart or retry.",
			InputSchema: mcpObjectSchema(map[string]any{
				"vps":    mcpStringProp("VPS name, display name or id"),
				"action": map[string]any{"type": "string", "enum": []string{"start", "stop", "restart", "retry"}, "description": "Action to perform"},
			}, "vps", "action"),
			Handler: s.toolVPSAction,
		},
		{
			Name:        "vps_rename",
			Description: "Change the display name of a VPS. This does not change the underlying service id/name.",
			InputSchema: mcpObjectSchema(map[string]any{
				"vps":  mcpStringProp("VPS name, display name or id"),
				"name": mcpStringProp("New display name"),
			}, "vps", "name"),
			Handler: s.toolVPSRename,
		},
		{
			Name:        "vps_snapshots_list",
			Description: "List snapshots for a VPS.",
			InputSchema: mcpObjectSchema(map[string]any{
				"vps": mcpStringProp("VPS name, display name or id"),
			}, "vps"),
			Handler: s.toolVPSSnapshotsList,
		},
		{
			Name:        "vps_snapshot_create",
			Description: "Create a snapshot of a VPS, optionally with a name.",
			InputSchema: mcpObjectSchema(map[string]any{
				"vps":  mcpStringProp("VPS name, display name or id"),
				"name": mcpStringProp("Optional snapshot name"),
			}, "vps"),
			Handler: s.toolVPSSnapshotCreate,
		},
		{
			Name:        "vps_snapshot_delete",
			Description: "Delete a snapshot by snapshot_id or name.",
			InputSchema: mcpObjectSchema(map[string]any{
				"vps":         mcpStringProp("VPS name, display name or id"),
				"snapshot_id": mcpStringProp("Snapshot id to delete"),
				"name":        mcpStringProp("Snapshot name to delete (used when snapshot_id is omitted)"),
			}, "vps"),
			Handler: s.toolVPSSnapshotDelete,
		},
		{
			Name:        "vps_exec",
			Description: "Execute a command in the VPS persistent session and return output and exit code. The VPS must be running.",
			InputSchema: mcpObjectSchema(map[string]any{
				"vps":     mcpStringProp("VPS name, display name or id"),
				"command": mcpStringProp("Shell command to execute"),
			}, "vps", "command"),
			Handler: s.toolVPSExec,
		},
		{
			Name:        "vps_file_list",
			Description: "List files in a directory on a VPS.",
			InputSchema: mcpObjectSchema(map[string]any{
				"vps":  mcpStringProp("VPS name, display name or id"),
				"path": mcpStringProp("Absolute remote directory path (default /)"),
			}, "vps"),
			Handler: s.toolVPSFileList,
		},
		{
			Name:        "vps_backup_list",
			Description: "List backups for a VPS.",
			InputSchema: mcpObjectSchema(map[string]any{
				"vps": mcpStringProp("VPS name, display name or id"),
			}, "vps"),
			Handler: s.toolVPSBackupsList,
		},
		{
			Name:        "vps_backup_start",
			Description: "Start an object-storage backup of a VPS snapshot.",
			InputSchema: mcpObjectSchema(map[string]any{
				"vps":           mcpStringProp("VPS name, display name or id"),
				"snapshot_name": mcpStringProp("Snapshot name to back up"),
				"snapshot_id":   mcpStringProp("Alias for snapshot_name"),
				"name":          mcpStringProp("Alias for snapshot_name"),
			}, "vps"),
			Handler: s.toolVPSBackupStart,
		},
	}
}

func (s *mcpServer) apiClient() (*api.Client, error) {
	client, err := s.newAPI()
	if err != nil {
		return nil, err
	}
	client.Verbose = VerboseOutput
	return client, nil
}

func (s *mcpServer) resolveVPSForTool(args map[string]any) (*api.Client, *api.VPS, error) {
	ref, err := mcpStringArg(args, "vps", true)
	if err != nil {
		return nil, nil, err
	}
	client, err := s.apiClient()
	if err != nil {
		return nil, nil, err
	}
	vps, err := findVPSByName(client, strings.TrimSpace(ref))
	if err != nil {
		return nil, nil, err
	}
	return client, vps, nil
}

func decodeAPIJSON(body []byte) any {
	var v any
	if err := json.Unmarshal(body, &v); err == nil {
		return v
	}
	return string(body)
}

func (s *mcpServer) toolVPSList(args map[string]any) (any, error) {
	client, err := s.apiClient()
	if err != nil {
		return nil, err
	}
	body, err := client.Get("/vps/list")
	if err != nil {
		return nil, fmt.Errorf("failed to fetch VPS list: %w", err)
	}
	var resp api.VPSListResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("failed to parse VPS list response: %w", err)
	}
	out := make([]vpsSummary, 0, len(resp.Data))
	for _, v := range resp.Data {
		out = append(out, vpsSummary{
			ID:          v.ID,
			Name:        v.Name,
			DisplayName: v.DisplayName,
			Status:      v.Status,
			IPv4Public:  v.PublicIP,
			Region:      v.Region,
			VCPU:        v.VCPU,
			RAM:         v.RAM,
			Storage:     v.Storage,
			Price:       v.Price,
			ExpiredAt:   v.ExpiresAt,
		})
	}
	return out, nil
}

func (s *mcpServer) toolVPSGet(args map[string]any) (any, error) {
	client, vps, err := s.resolveVPSForTool(args)
	if err != nil {
		return nil, err
	}
	body, err := client.Get("/vps/detail?vps_id=" + url.QueryEscape(vps.ID))
	if err != nil {
		return nil, fmt.Errorf("failed to get VPS details: %w", err)
	}
	return decodeAPIJSON(body), nil
}

func (s *mcpServer) toolVPSUsage(args map[string]any) (any, error) {
	client, vps, err := s.resolveVPSForTool(args)
	if err != nil {
		return nil, err
	}
	body, err := client.Get("/vps/usage?vps_id=" + url.QueryEscape(vps.ID))
	if err != nil {
		return nil, fmt.Errorf("failed to get VPS usage: %w", err)
	}
	return decodeAPIJSON(body), nil
}

func (s *mcpServer) toolVPSAction(args map[string]any) (any, error) {
	action, err := mcpStringArg(args, "action", true)
	if err != nil {
		return nil, err
	}
	action = strings.ToLower(strings.TrimSpace(action))
	switch action {
	case "start", "stop", "restart", "retry":
	default:
		return nil, fmt.Errorf("invalid action %q: must be one of start, stop, restart, retry", action)
	}
	client, vps, err := s.resolveVPSForTool(args)
	if err != nil {
		return nil, err
	}
	body, err := client.Post("/vps/action", map[string]any{
		"vps_id": vps.ID,
		"action": action,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to %s VPS: %w", action, err)
	}
	return decodeAPIJSON(body), nil
}

func (s *mcpServer) toolVPSRename(args map[string]any) (any, error) {
	name, err := mcpStringArg(args, "name", true)
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("argument \"name\" must not be empty")
	}
	client, vps, err := s.resolveVPSForTool(args)
	if err != nil {
		return nil, err
	}
	body, err := client.Post("/vps/update-name", map[string]any{
		"vps_id":       vps.ID,
		"display_name": name,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to rename VPS: %w", err)
	}
	return decodeAPIJSON(body), nil
}

func (s *mcpServer) toolVPSSnapshotsList(args map[string]any) (any, error) {
	client, vps, err := s.resolveVPSForTool(args)
	if err != nil {
		return nil, err
	}
	body, err := client.Get("/vps/snapshots?vps_id=" + url.QueryEscape(vps.ID))
	if err != nil {
		return nil, fmt.Errorf("failed to list snapshots: %w", err)
	}
	return decodeAPIJSON(body), nil
}

func (s *mcpServer) toolVPSSnapshotCreate(args map[string]any) (any, error) {
	name, err := mcpStringArg(args, "name", false)
	if err != nil {
		return nil, err
	}
	client, vps, err := s.resolveVPSForTool(args)
	if err != nil {
		return nil, err
	}
	req := map[string]any{"vps_id": vps.ID}
	if strings.TrimSpace(name) != "" {
		req["name"] = strings.TrimSpace(name)
	}
	body, err := client.Post("/vps/snapshots/create", req)
	if err != nil {
		return nil, fmt.Errorf("failed to create snapshot: %w", err)
	}
	return decodeAPIJSON(body), nil
}

func (s *mcpServer) toolVPSSnapshotDelete(args map[string]any) (any, error) {
	snapshotID, err := mcpStringArg(args, "snapshot_id", false)
	if err != nil {
		return nil, err
	}
	name, err := mcpStringArg(args, "name", false)
	if err != nil {
		return nil, err
	}
	snapshotID = strings.TrimSpace(snapshotID)
	name = strings.TrimSpace(name)
	if snapshotID == "" && name == "" {
		return nil, errors.New("one of \"snapshot_id\" or \"name\" is required")
	}
	client, vps, err := s.resolveVPSForTool(args)
	if err != nil {
		return nil, err
	}
	snapshotName := snapshotID
	if snapshotName == "" {
		snapshotName = name
	}
	body, err := client.Post("/vps/snapshots/delete", map[string]any{
		"vps_id":        vps.ID,
		"snapshot_name": snapshotName,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to delete snapshot: %w", err)
	}
	return decodeAPIJSON(body), nil
}

func (s *mcpServer) toolVPSExec(args map[string]any) (any, error) {
	command, err := mcpStringArg(args, "command", true)
	if err != nil {
		return nil, err
	}
	client, vps, err := s.resolveVPSForTool(args)
	if err != nil {
		return nil, err
	}
	if strings.ToUpper(vps.Status) != "RUNNING" {
		return nil, fmt.Errorf("VPS %q is not running (status: %s)", vps.DisplayName, vps.Status)
	}
	body, err := client.PostWithTimeout("/vps/session/exec", map[string]string{
		"uuid":    vps.ID,
		"command": command,
	}, 60*time.Second)
	if err != nil {
		return nil, fmt.Errorf("failed to execute command: %w", err)
	}
	return decodeAPIJSON(body), nil
}

func (s *mcpServer) toolVPSFileList(args map[string]any) (any, error) {
	path, err := mcpStringArg(args, "path", false)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(path) == "" {
		path = "/"
	}
	client, vps, err := s.resolveVPSForTool(args)
	if err != nil {
		return nil, err
	}
	q := fmt.Sprintf("/vps/file/list?vps_id=%s&remote_path=%s",
		url.QueryEscape(vps.ID), url.QueryEscape(path))
	body, err := client.Get(q)
	if err != nil {
		var apiErr *api.APIError
		if errors.As(err, &apiErr) {
			switch apiErr.StatusCode {
			case http.StatusNotFound:
				return nil, fmt.Errorf("%s: not found", path)
			case http.StatusForbidden:
				return nil, fmt.Errorf("%s: access denied", path)
			}
		}
		return nil, fmt.Errorf("failed to list %s: %w", path, err)
	}
	return decodeAPIJSON(body), nil
}

func (s *mcpServer) toolVPSBackupsList(args map[string]any) (any, error) {
	client, vps, err := s.resolveVPSForTool(args)
	if err != nil {
		return nil, err
	}
	body, err := client.Get("/vps/snapshots/backup/list?vps_id=" + url.QueryEscape(vps.ID))
	if err != nil {
		return nil, fmt.Errorf("failed to list backups: %w", err)
	}
	return decodeAPIJSON(body), nil
}

func (s *mcpServer) toolVPSBackupStart(args map[string]any) (any, error) {
	snapshot := ""
	for _, key := range []string{"snapshot_name", "snapshot_id", "name"} {
		v, err := mcpStringArg(args, key, false)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(v) != "" {
			snapshot = strings.TrimSpace(v)
			break
		}
	}
	if snapshot == "" {
		return nil, errors.New("one of \"snapshot_name\" or \"snapshot_id\" is required")
	}
	client, vps, err := s.resolveVPSForTool(args)
	if err != nil {
		return nil, err
	}
	body, err := client.Post("/vps/snapshots/backup/start", map[string]any{
		"vps_id":        vps.ID,
		"snapshot_name": snapshot,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to start backup: %w", err)
	}
	return decodeAPIJSON(body), nil
}
