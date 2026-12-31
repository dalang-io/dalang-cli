package cmd

import (
	"strings"
	"testing"
)

func TestMicroVMMCPToolsRegistered(t *testing.T) {
	srv := newMCPServer(strings.NewReader(""), nil, nil)
	for _, name := range []string{"microvm_catalog", "microvm_list", "microvm_get", "microvm_usage", "microvm_order", "microvm_action"} {
		tool := mcpFindTool(t, srv, name)
		if tool.Handler == nil {
			t.Fatalf("%s has no handler", name)
		}
	}
	action := mcpFindTool(t, srv, "microvm_action")
	props, _ := action.InputSchema["properties"].(map[string]any)
	act, _ := props["action"].(map[string]any)
	enum, _ := act["enum"].([]string)
	want := map[string]bool{"start": true, "stop": true, "restart": true, "delete": true, "rename": true, "set_ssh_key": true}
	if len(enum) != len(want) {
		t.Fatalf("microvm_action enum = %v, want all six actions", enum)
	}
	for _, v := range enum {
		if !want[v] {
			t.Fatalf("unexpected action enum value %q", v)
		}
	}
	req, _ := action.InputSchema["required"].([]string)
	joined := strings.Join(req, ",")
	for _, k := range []string{"id", "action", "confirm"} {
		if !strings.Contains(joined, k) {
			t.Errorf("microvm_action required = %v, missing %s", req, k)
		}
	}
	order := mcpFindTool(t, srv, "microvm_order")
	oprops, _ := order.InputSchema["properties"].(map[string]any)
	if _, ok := oprops["ssh_public_key"]; !ok {
		t.Errorf("microvm_order schema missing ssh_public_key")
	}
}

func TestMicroVMMCPValidation(t *testing.T) {
	srv := newMCPServer(strings.NewReader(""), nil, nil)
	cases := []struct {
		tool string
		args map[string]any
		want string
	}{
		{"microvm_order", map[string]any{"name": "x"}, "confirm=true"},
		{"microvm_action", map[string]any{"id": "mvm-1", "action": "stop"}, "confirm=true"},
		{"microvm_action", map[string]any{"id": "mvm-1", "action": "reboot", "confirm": true}, "invalid action"},
		{"microvm_action", map[string]any{"id": "mvm-1", "action": "rename", "confirm": true}, "requires a non-empty name"},
		{"microvm_action", map[string]any{"id": "mvm-1", "action": "set_ssh_key", "confirm": true}, "requires ssh_public_key"},
		{"microvm_get", map[string]any{}, "id"},
	}
	for _, tc := range cases {
		res := mcpCallTool(t, srv, tc.tool, tc.args)
		if !res.IsError {
			t.Fatalf("%s(%v) succeeded, want error", tc.tool, tc.args)
		}
		if txt := mcpResultText(t, res); !strings.Contains(txt, tc.want) {
			t.Errorf("%s(%v) error = %q, want substring %q", tc.tool, tc.args, txt, tc.want)
		}
	}
}

func TestMicroVMHelpers(t *testing.T) {
	mv := microVMInfo{ID: "mvm-1", DisplayName: "web", SSHHost: "ssh.microvm.dalang.io", SSHPort: 22001}
	if got := microVMSSHCommand(mv); got != "ssh -p 22001 root@ssh.microvm.dalang.io" {
		t.Fatalf("ssh command = %q", got)
	}
	if got := microVMSSHCommand(microVMInfo{}); got != "" {
		t.Fatalf("empty ssh command = %q", got)
	}
	if got := formatThousands(50000); got != "50.000" {
		t.Fatalf("formatThousands = %q", got)
	}
}
