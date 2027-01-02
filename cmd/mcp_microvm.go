package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/dalang-io/dalang-cli/internal/api"
)

// MicroVM tools for `dalang mcp`. The hosted API MCP exposes the same tool
// names; this local server lets an agent on a computer that only has the CLI
// manage MicroVM BloodOS instances too.

func (s *mcpServer) microvmTools() []mcpTool {
	return []mcpTool{
		{
			Name:        "microvm_catalog",
			Description: "Read the Dalang MicroVM tiers (micro: 0.5 vCPU/512 MiB/1 GiB at 1000 IDR/hour; pro: 1 vCPU/1 GiB/2 GiB at 2000 IDR/hour), OS options (bleedos, wayangos, klenikos, or nixos), capacity, wallet balance and top-up rule (zero balance needs a 50000 IDR invoice).",
			InputSchema: mcpObjectSchema(map[string]any{}),
			Handler:     s.toolMicroVMCatalog,
		},
		{
			Name:        "microvm_list",
			Description: "List the authenticated user's MicroVMs (excluding deleted) with status, IPv6/ipv6_ready, web hostname/URL, SSH host/port and billing fields.",
			InputSchema: mcpObjectSchema(map[string]any{}),
			Handler:     s.toolMicroVMList,
		},
		{
			Name:        "microvm_get",
			Description: "Get one MicroVM by id: status, IPv6 readiness, shared IPv4 web URL, ssh_host/ssh_port, ssh_public_key/ssh_key_configured, accrued NET, last_error. Use ssh -p <ssh_port> root@<ssh_host> after setting a key.",
			InputSchema: mcpObjectSchema(map[string]any{
				"id": mcpStringProp("MicroVM id from microvm_list (mvm-...)"),
			}, "id"),
			Handler: s.toolMicroVMGet,
		},
		{
			Name:        "microvm_usage",
			Description: "Get current CPU/memory usage for one MicroVM.",
			InputSchema: mcpObjectSchema(map[string]any{
				"id": mcpStringProp("MicroVM id from microvm_list (mvm-...)"),
			}, "id"),
			Handler: s.toolMicroVMUsage,
		},
		{
			Name:        "microvm_order",
			Description: "Order a MicroVM (tier=micro: 0.5 vCPU/512 MiB/1 GiB at NET 1000 IDR/hour; tier=pro: 1 vCPU/1 GiB/2 GiB at NET 2000 IDR/hour; per-second, 60s minimum; default tier=micro), choosing os=bleedos (default, BloodyKernel), os=wayangos (WayangOS 1.0.33 Linux), os=klenikos (KlenikOS 15.2 FreeBSD 15.2-RELEASE), or os=nixos (NixOS 25.11 Linux); wayangos, klenikos and nixos support direct IPv6. Requires confirm=true and owner approval. Optional ssh_public_key (1-4 OpenSSH lines) for root SSH. Any positive wallet balance orders directly; a zero balance returns awaiting_topup with a 50000 IDR invoice_url and provisioning starts automatically after payment.",
			InputSchema: mcpObjectSchema(map[string]any{
				"name":            mcpStringProp("Optional display name (max 100 chars)"),
				"os":              map[string]any{"type": "string", "enum": []string{"bleedos", "wayangos", "klenikos", "nixos"}, "description": "Guest OS: bleedos (default, BloodyKernel), wayangos (WayangOS Linux), klenikos (KlenikOS FreeBSD 15.2), or nixos (NixOS 25.11 Linux); wayangos/klenikos/nixos have direct IPv6"},
				"tier":            map[string]any{"type": "string", "enum": []string{"micro", "pro"}, "description": "Plan tier: micro (0.5 vCPU, 512 MiB, 1 GiB, 1000 IDR/hour NET; default) or pro (1 vCPU, 1 GiB, 2 GiB, 2000 IDR/hour NET)"},
				"ssh_public_key":  mcpStringProp("Optional OpenSSH public key line(s), one per line (max 4) for root SSH"),
				"idempotency_key": mcpStringProp("Optional idempotency key so retries do not double-order"),
				"confirm": map[string]any{
					"type":        "boolean",
					"description": "Must be true, only after the owner approved the order and its cost",
				},
			}, "confirm"),
			Handler: s.toolMicroVMOrder,
		},
		{
			Name:        "microvm_action",
			Description: "Manage a MicroVM: action start|stop|restart|delete|rename|set_ssh_key. Requires confirm=true and owner approval. rename needs name; set_ssh_key takes ssh_public_key (empty clears the key) and force-restarts a running VM. start needs a positive wallet balance (> 0 IDR); stop/delete settle metered billing.",
			InputSchema: mcpObjectSchema(map[string]any{
				"id":              mcpStringProp("MicroVM id (mvm-...)"),
				"action":          map[string]any{"type": "string", "enum": []string{"start", "stop", "restart", "delete", "rename", "set_ssh_key"}, "description": "Action to perform"},
				"name":            mcpStringProp("New display name (required for rename)"),
				"ssh_public_key":  mcpStringProp("OpenSSH public key line(s) for set_ssh_key (one per line, max 4; empty string clears the key)"),
				"idempotency_key": mcpStringProp("Optional idempotency key"),
				"confirm": map[string]any{
					"type":        "boolean",
					"description": "Must be true, only after the owner approved the action",
				},
			}, "id", "action", "confirm"),
			Handler: s.toolMicroVMAction,
		},
	}
}

func (s *mcpServer) toolMicroVMClient() (*api.Client, error) {
	client, err := s.apiClient()
	if err != nil {
		return nil, err
	}
	return client, nil
}

// microVMAPIData unwraps the API envelope and turns a failure into an error
// that keeps the API error code and message.
func microVMAPIData(body []byte) (any, error) {
	var env struct {
		Success bool            `json:"success"`
		Error   string          `json:"error"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("invalid API response: %w", err)
	}
	if !env.Success {
		msg := env.Message
		if msg == "" {
			msg = env.Error
		}
		if env.Error != "" && env.Error != msg {
			msg = env.Error + ": " + msg
		}
		if msg == "" {
			msg = "MicroVM API request failed"
		}
		return nil, errors.New(msg)
	}
	if len(env.Data) == 0 {
		return map[string]any{}, nil
	}
	var data any
	if err := json.Unmarshal(env.Data, &data); err != nil {
		return string(env.Data), nil
	}
	return data, nil
}

func microVMArgString(args map[string]any, key string) (string, bool, error) {
	v, ok := args[key]
	if !ok || v == nil {
		return "", false, nil
	}
	switch t := v.(type) {
	case string:
		return t, true, nil
	default:
		return "", true, fmt.Errorf("argument %q must be a string", key)
	}
}

func microVMConfirm(args map[string]any, what string) error {
	v, ok := args["confirm"].(bool)
	if !ok || !v {
		return fmt.Errorf("confirm=true is required to %s", what)
	}
	return nil
}

func (s *mcpServer) toolMicroVMCatalog(args map[string]any) (any, error) {
	client, err := s.toolMicroVMClient()
	if err != nil {
		return nil, err
	}
	body, err := client.Get("/microvm/catalog")
	if err != nil {
		return nil, fmt.Errorf("failed to read MicroVM catalog: %w", err)
	}
	return microVMAPIData(body)
}

func (s *mcpServer) toolMicroVMList(args map[string]any) (any, error) {
	client, err := s.toolMicroVMClient()
	if err != nil {
		return nil, err
	}
	body, err := client.Get("/microvm/list")
	if err != nil {
		return nil, fmt.Errorf("failed to list MicroVMs: %w", err)
	}
	return microVMAPIData(body)
}

func (s *mcpServer) toolMicroVMGet(args map[string]any) (any, error) {
	id, err := mcpStringArg(args, "id", true)
	if err != nil {
		return nil, err
	}
	client, err := s.toolMicroVMClient()
	if err != nil {
		return nil, err
	}
	body, err := client.Get("/microvm/detail?id=" + url.QueryEscape(strings.TrimSpace(id)))
	if err != nil {
		return nil, fmt.Errorf("failed to get MicroVM: %w", err)
	}
	return microVMAPIData(body)
}

func (s *mcpServer) toolMicroVMUsage(args map[string]any) (any, error) {
	id, err := mcpStringArg(args, "id", true)
	if err != nil {
		return nil, err
	}
	client, err := s.toolMicroVMClient()
	if err != nil {
		return nil, err
	}
	body, err := client.Get("/microvm/usage?id=" + url.QueryEscape(strings.TrimSpace(id)))
	if err != nil {
		return nil, fmt.Errorf("failed to get MicroVM usage: %w", err)
	}
	return microVMAPIData(body)
}

func (s *mcpServer) toolMicroVMOrder(args map[string]any) (any, error) {
	if err := microVMConfirm(args, "order a MicroVM"); err != nil {
		return nil, err
	}
	req := map[string]any{}
	if name, ok, err := microVMArgString(args, "name"); err != nil {
		return nil, err
	} else if ok && strings.TrimSpace(name) != "" {
		req["name"] = strings.TrimSpace(name)
	}
	if osName, ok, err := microVMArgString(args, "os"); err != nil {
		return nil, err
	} else if ok && strings.TrimSpace(osName) != "" {
		n, nerr := normalizeMicroVMOS(osName)
		if nerr != nil {
			return nil, nerr
		}
		req["os"] = n
	}
	if tier, ok, err := microVMArgString(args, "tier"); err != nil {
		return nil, err
	} else if ok && strings.TrimSpace(tier) != "" {
		t, terr := normalizeMicroVMTier(tier)
		if terr != nil {
			return nil, terr
		}
		req["tier"] = t
	}
	if key, ok, err := microVMArgString(args, "ssh_public_key"); err != nil {
		return nil, err
	} else if ok && strings.TrimSpace(key) != "" {
		req["ssh_public_key"] = key
	}
	if idem, ok, err := microVMArgString(args, "idempotency_key"); err != nil {
		return nil, err
	} else if ok && strings.TrimSpace(idem) != "" {
		req["idempotency_key"] = strings.TrimSpace(idem)
	}
	client, err := s.toolMicroVMClient()
	if err != nil {
		return nil, err
	}
	body, err := client.Post("/microvm/order", req)
	if err != nil {
		return nil, fmt.Errorf("failed to order MicroVM: %w", err)
	}
	return microVMAPIData(body)
}

func (s *mcpServer) toolMicroVMAction(args map[string]any) (any, error) {
	if err := microVMConfirm(args, "perform a MicroVM action"); err != nil {
		return nil, err
	}
	id, err := mcpStringArg(args, "id", true)
	if err != nil {
		return nil, err
	}
	action, err := mcpStringArg(args, "action", true)
	if err != nil {
		return nil, err
	}
	action = strings.ToLower(strings.TrimSpace(action))
	switch action {
	case "start", "stop", "restart", "delete", "rename", "set_ssh_key":
	default:
		return nil, fmt.Errorf("invalid action %q: must be one of start, stop, restart, delete, rename, set_ssh_key", action)
	}
	req := map[string]any{"id": strings.TrimSpace(id), "action": action}
	if idem, ok, err := microVMArgString(args, "idempotency_key"); err != nil {
		return nil, err
	} else if ok && strings.TrimSpace(idem) != "" {
		req["idempotency_key"] = strings.TrimSpace(idem)
	}
	if action == "rename" {
		name, ok, err := microVMArgString(args, "name")
		if err != nil {
			return nil, err
		}
		if !ok || strings.TrimSpace(name) == "" {
			return nil, errors.New("rename requires a non-empty name")
		}
		req["name"] = strings.TrimSpace(name)
	}
	if action == "set_ssh_key" {
		key, ok, err := microVMArgString(args, "ssh_public_key")
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errors.New("set_ssh_key requires ssh_public_key (use an empty string to clear the key)")
		}
		req["ssh_public_key"] = key
	}
	client, err := s.toolMicroVMClient()
	if err != nil {
		return nil, err
	}
	body, err := client.Post("/microvm/action", req)
	if err != nil {
		return nil, fmt.Errorf("failed to %s MicroVM: %w", action, err)
	}
	return microVMAPIData(body)
}
