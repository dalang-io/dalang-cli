package cmd

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/dalang-io/dalang-cli/internal/api"
)

// dalang microvm: order and manage Dalang MicroVM BloodOS instances.
//
// The API owns pricing, wallet gates, state machine and capacity. This file only
// calls /microvm/* and prints what the API returns; it never calculates a price.

type microVMInfo struct {
	ID                string  `json:"id"`
	Name              string  `json:"name"`
	DisplayName       string  `json:"display_name"`
	Status            string  `json:"status"`
	OS                string  `json:"os"`
	OSName            string  `json:"os_name"`
	VCPU              float64 `json:"vcpu"`
	RamMB             int     `json:"ram_mb"`
	StorageGB         int     `json:"storage_gb"`
	IPv6              string  `json:"ipv6"`
	IPv6Ready         bool    `json:"ipv6_ready"`
	IPv4WebHostname   string  `json:"ipv4_web_hostname"`
	IPv4WebURL        string  `json:"ipv4_web_url"`
	SSHPublicKey      string  `json:"ssh_public_key"`
	SSHKeyConfigured  bool    `json:"ssh_key_configured"`
	SSHHost           string  `json:"ssh_host"`
	SSHPort           int     `json:"ssh_port"`
	Node              string  `json:"node"`
	IncusName         string  `json:"incus_name"`
	RateNetIDRPerHour int64   `json:"rate_net_idr_per_hour"`
	SecondsBilled     int64   `json:"seconds_billed"`
	CurrentRunSeconds int64   `json:"current_run_seconds"`
	AccruedNetIDR     int64   `json:"accrued_net_idr"`
	BilledNetIDR      int64   `json:"billed_net_idr"`
	BilledGrossIDR    int64   `json:"billed_gross_idr"`
	CreatedAt         string  `json:"created_at"`
	UpdatedAt         string  `json:"updated_at"`
	StartedAt         string  `json:"started_at"`
	LastError         string  `json:"last_error"`
}

type microVMTopupInfo struct {
	AmountIDR  int64  `json:"amount_idr"`
	InvoiceURL string `json:"invoice_url"`
	InvoiceID  string `json:"invoice_id"`
	ExpiresAt  string `json:"expires_at"`
}

type microVMActionBilling struct {
	Seconds  int64 `json:"seconds"`
	NetIDR   int64 `json:"net_idr"`
	GrossIDR int64 `json:"gross_idr"`
	Charged  bool  `json:"charged"`
}

type microVMActionData struct {
	MicroVM microVMInfo           `json:"microvm"`
	Billing *microVMActionBilling `json:"billing,omitempty"`
}

type microVMOrderData struct {
	Status  string            `json:"status"`
	MicroVM microVMInfo       `json:"microvm"`
	Topup   *microVMTopupInfo `json:"topup,omitempty"`
}

type microVMEnvelope struct {
	Success bool            `json:"success"`
	Message string          `json:"message"`
	Error   string          `json:"error"`
	Data    json.RawMessage `json:"data"`
}

const microVMCmdUsage = "usage: dalang microvm <list|get|catalog|order|start|stop|restart|delete|rename|key|ssh|shell|usage> ..."

func cmdMicroVM(args []string) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "help" {
		printMicroVMHelp()
		return nil
	}
	rest := args[1:]
	switch args[0] {
	case "list", "ls":
		return microVMList()
	case "catalog", "plans", "plan":
		return microVMCatalog()
	case "get", "show", "info":
		return microVMGet(rest)
	case "order", "create", "new":
		return microVMOrder(rest)
	case "start":
		return microVMActionSimple(rest, "start")
	case "stop":
		return microVMActionSimple(rest, "stop")
	case "restart", "reboot":
		return microVMActionSimple(rest, "restart")
	case "delete", "destroy", "rm":
		return microVMDeleteCmd(rest)
	case "rename":
		return microVMRename(rest)
	case "key", "set-key", "set-key-ssh", "ssh-key":
		return microVMKey(rest)
	case "ssh":
		return microVMSSH(rest)
	case "shell", "console", "terminal":
		return microVMShell(rest)
	case "usage":
		return microVMUsage(rest)
	}
	return fmt.Errorf("unknown microvm command %q (%s)", args[0], microVMCmdUsage)
}

func microVMClient() (*api.Client, error) {
	client, err := api.NewAuthenticatedClient()
	if err != nil {
		return nil, err
	}
	client.Verbose = VerboseOutput
	return client, nil
}

func newMicroVMIdemKey() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("cli-%d", time.Now().UnixNano())
	}
	return "cli-" + hex.EncodeToString(b)
}

func decodeMicroVMEnvelope(body []byte) (microVMEnvelope, error) {
	var env microVMEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return env, err
	}
	return env, nil
}

func formatMicroVMMoney(n int64) string {
	return fmt.Sprintf("Rp%s", formatThousands(n))
}

func formatThousands(n int64) string {
	s := fmt.Sprintf("%d", n)
	if n < 0 {
		s = s[1:]
	}
	var out []byte
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, '.')
		}
		out = append(out, byte(c))
	}
	if n < 0 {
		return "-" + string(out)
	}
	return string(out)
}

func microVMListAll(client *api.Client) ([]microVMInfo, error) {
	body, err := client.Get("/microvm/list")
	if err != nil {
		return nil, fmt.Errorf("could not list MicroVMs: %w", err)
	}
	var out struct {
		Data struct {
			MicroVMs []microVMInfo `json:"microvms"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("could not read the MicroVM list: %w", err)
	}
	return out.Data.MicroVMs, nil
}

// resolveMicroVM finds a MicroVM by id, name or display name.
func resolveMicroVM(client *api.Client, ref string) (microVMInfo, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return microVMInfo{}, errors.New("MicroVM id or name is required")
	}
	mvs, err := microVMListAll(client)
	if err != nil {
		return microVMInfo{}, err
	}
	var hits []microVMInfo
	for _, fold := range []bool{false, true} {
		for _, mv := range mvs {
			eq := func(a string) bool {
				if a == "" {
					return false
				}
				if fold {
					return strings.EqualFold(a, ref)
				}
				return a == ref
			}
			if eq(mv.ID) || eq(mv.Name) || eq(mv.DisplayName) {
				hits = append(hits, mv)
			}
		}
		if len(hits) > 0 {
			break
		}
	}
	switch len(hits) {
	case 0:
		return microVMInfo{}, fmt.Errorf("no MicroVM '%s'. List yours with 'dalang microvm list'", ref)
	case 1:
		return hits[0], nil
	}
	var lines []string
	for _, h := range hits {
		lines = append(lines, fmt.Sprintf("  %s  %s", h.ID, microVMName(h)))
	}
	return microVMInfo{}, fmt.Errorf("'%s' matches %d MicroVMs; use the id of the one you mean:\n%s", ref, len(hits), strings.Join(lines, "\n"))
}

func microVMName(mv microVMInfo) string {
	if mv.DisplayName != "" {
		return mv.DisplayName
	}
	if mv.Name != "" {
		return mv.Name
	}
	return mv.ID
}

func microVMSSHCommand(mv microVMInfo) string {
	if mv.SSHHost == "" || mv.SSHPort == 0 {
		return ""
	}
	return fmt.Sprintf("ssh -p %d root@%s", mv.SSHPort, mv.SSHHost)
}

func microVMList() error {
	client, err := microVMClient()
	if err != nil {
		return err
	}
	mvs, err := microVMListAll(client)
	if err != nil {
		return err
	}
	if jsonOutput {
		if mvs == nil {
			mvs = []microVMInfo{}
		}
		emitJSON(mvs)
		return nil
	}
	if len(mvs) == 0 {
		say("No MicroVMs. Order one with: dalang microvm order --name web-1 --ssh-key-file ~/.ssh/id_ed25519.pub --yes")
		return nil
	}
	fmt.Printf("%-26s %-20s %-14s %-28s %s\n", "ID", "NAME", "STATUS", "WEB", "SSH")
	for _, mv := range mvs {
		ssh := microVMSSHCommand(mv)
		if ssh == "" {
			ssh = "-"
		}
		fmt.Printf("%-26s %-20s %-14s %-28s %s\n", mv.ID, truncate(microVMName(mv), 20), mv.Status, truncate(mv.IPv4WebURL, 28), ssh)
	}
	return nil
}

func microVMCatalog() error {
	client, err := microVMClient()
	if err != nil {
		return err
	}
	body, err := client.Get("/microvm/catalog")
	if err != nil {
		return fmt.Errorf("could not read MicroVM catalog: %w", err)
	}
	if jsonOutput {
		env, err := decodeMicroVMEnvelope(body)
		if err == nil {
			fmt.Println(string(env.Data))
		} else {
			fmt.Println(string(body))
		}
		return nil
	}
	var out struct {
		Data struct {
			Plan          map[string]any   `json:"plan"`
			Tiers         []map[string]any `json:"tiers"`
			OSOptions     []map[string]any `json:"os_options"`
			Capacity      map[string]any   `json:"capacity"`
			Wallet        map[string]any   `json:"wallet"`
			Topup         map[string]any   `json:"topup"`
			OrdersEnabled *bool            `json:"orders_enabled"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return fmt.Errorf("could not read MicroVM catalog: %w", err)
	}
	fmt.Printf("Plan: %v\n", out.Data.Plan["name"])
	fmt.Printf("SKU: %v · %v vCPU · %v MB RAM · %v GB disk\n", out.Data.Plan["sku"], out.Data.Plan["vcpu"], out.Data.Plan["ram_mb"], out.Data.Plan["storage_gb"])
	price := out.Data.Plan["rate_net_idr_per_hour"]
	if price == nil {
		price = out.Data.Plan["price_net_idr_per_hour"]
	}
	fmt.Printf("Price: NET %v IDR/hour (per-second metering, 60s minimum) + PPN 11%%\n", price)
	for _, t := range out.Data.Tiers {
		fmt.Printf("Tier %v (%v): %v vCPU · %v MiB RAM · %v GiB disk · NET %v IDR/hour\n",
			t["id"], t["name"], t["vcpu"], t["ram_mb"], t["storage_gb"], t["price_net_idr_per_hour"])
	}
	if len(out.Data.OSOptions) > 0 {
		for _, o := range out.Data.OSOptions {
			def := ""
			if b, ok := o["default"].(bool); ok && b {
				def = " (default)"
			}
			fmt.Printf("OS: %v — %v%v · ipv6_ready=%v\n", o["id"], o["name"], def, o["ipv6_ready"])
		}
	}
	fmt.Printf("Capacity: %v available of %v\n", out.Data.Capacity["available"], out.Data.Capacity["total"])
	fmt.Printf("Wallet: balance %v IDR · eligible=%v\n", out.Data.Wallet["balance"], out.Data.Wallet["eligible"])
	fmt.Printf("Top-up: below %v IDR requires a %v IDR top-up\n", out.Data.Topup["required_below_idr"], out.Data.Topup["amount_idr"])
	if out.Data.OrdersEnabled != nil {
		fmt.Printf("Orders enabled: %v\n", *out.Data.OrdersEnabled)
	}
	return nil
}

func microVMGet(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: dalang microvm get <id|name>")
	}
	client, err := microVMClient()
	if err != nil {
		return err
	}
	mv, err := resolveMicroVM(client, args[0])
	if err != nil {
		return err
	}
	if jsonOutput {
		emitJSON(mv)
		return nil
	}
	printMicroVMDetail(mv)
	return nil
}

func printMicroVMDetail(mv microVMInfo) {
	fmt.Printf("ID:        %s\n", mv.ID)
	fmt.Printf("Name:      %s\n", microVMName(mv))
	fmt.Printf("Status:    %s\n", mv.Status)
	if mv.OS != "" {
		fmt.Printf("OS:        %s (%s)\n", mv.OSName, mv.OS)
	}
	fmt.Printf("Spec:      %g vCPU · %d MB RAM · %d GB disk\n", mv.VCPU, mv.RamMB, mv.StorageGB)
	fmt.Printf("IPv6:      %s (ready=%v)\n", orDash(mv.IPv6), mv.IPv6Ready)
	fmt.Printf("Web URL:   %s\n", orDash(mv.IPv4WebURL))
	fmt.Printf("SSH:       %s\n", orDash(microVMSSHCommand(mv)))
	fmt.Printf("SSH key:   configured=%v\n", mv.SSHKeyConfigured)
	if mv.SSHPublicKey != "" {
		fmt.Printf("Public key: %s\n", strings.ReplaceAll(mv.SSHPublicKey, "\n", "\n           "))
	}
	fmt.Printf("Billing:   NET %d IDR/hour · billed %d s · accrued NET %d IDR (gross %d)\n", mv.RateNetIDRPerHour, mv.SecondsBilled, mv.AccruedNetIDR, mv.BilledGrossIDR)
	if mv.StartedAt != "" {
		fmt.Printf("Started:   %s\n", mv.StartedAt)
	}
	if mv.LastError != "" {
		fmt.Printf("Last error: %s\n", mv.LastError)
	}
}

func orDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func readSSHKeyArg(keyFile, keyInline string) (string, error) {
	if strings.TrimSpace(keyInline) != "" {
		return strings.TrimSpace(keyInline), nil
	}
	if strings.TrimSpace(keyFile) == "" {
		return "", nil
	}
	if keyFile == "-" {
		data, err := os.ReadFile("/dev/stdin")
		if err != nil {
			return "", fmt.Errorf("could not read SSH key from stdin: %w", err)
		}
		return strings.TrimSpace(string(data)), nil
	}
	data, err := os.ReadFile(keyFile)
	if err != nil {
		return "", fmt.Errorf("could not read SSH key file %s: %w", keyFile, err)
	}
	return strings.TrimSpace(string(data)), nil
}

func normalizeMicroVMOS(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return "bleedos", nil
	}
	switch v {
	case "bleedos", "bleed-os", "bloodos", "bloody":
		return "bleedos", nil
	case "wayangos", "wayang-os", "wayang":
		return "wayangos", nil
	case "klenikos", "klenik-os", "klenik", "freebsd":
		return "klenikos", nil
	case "nixos", "nix-os", "nix":
		return "nixos", nil
	}
	return "", fmt.Errorf("unsupported --os %q (supported: bleedos, wayangos, klenikos, nixos)", v)
}

func normalizeMicroVMTier(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return "micro", nil
	}
	switch v {
	case "micro", "small", "basic", "tier0", "tier-0", "0":
		return "micro", nil
	case "pro", "large", "standard", "tier1", "tier-1", "1":
		return "pro", nil
	}
	return "", fmt.Errorf("unsupported --tier %q (supported: micro, pro)", v)
}

func microVMRateForTier(tier string) int64 {
	if tier == "pro" {
		return 2000
	}
	return 1000
}

func microVMOrder(args []string) error {
	var name, osName, tierName, keyFile, keyInline, idem string
	fs := newFlags("microvm order")
	fs.StringVar(&name, "name", "", "")
	fs.StringVar(&osName, "os", "bleedos", "guest OS: bleedos (default), wayangos, klenikos, or nixos")
	fs.StringVar(&tierName, "tier", "micro", "plan tier: micro (0.5 vCPU/512MB/1GB, default) or pro (1 vCPU/1GB/2GB)")
	fs.StringVar(&keyFile, "ssh-key-file", "", "")
	fs.StringVar(&keyInline, "ssh-key", "", "")
	fs.StringVar(&idem, "idempotency-key", "", "")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) > 0 {
		return errors.New("usage: dalang microvm order [--name NAME] [--os bleedos|wayangos|klenikos|nixos] [--tier micro|pro] [--ssh-key-file PATH|--ssh-key KEY] [--idempotency-key KEY] [--yes]")
	}
	osName, err = normalizeMicroVMOS(osName)
	if err != nil {
		return err
	}
	tierName, err = normalizeMicroVMTier(tierName)
	if err != nil {
		return err
	}
	sshKey, err := readSSHKeyArg(keyFile, keyInline)
	if err != nil {
		return err
	}
	if err := requireConfirmation(fmt.Sprintf("Order a MicroVM (%s, tier %s)? Billing is NET %d IDR/hour per second (60s minimum), plus PPN; any positive wallet balance can order, while a zero balance returns a 50000 IDR top-up invoice.", osName, tierName, microVMRateForTier(tierName))); err != nil {
		return err
	}
	client, err := microVMClient()
	if err != nil {
		return err
	}
	if idem == "" {
		idem = newMicroVMIdemKey()
	}
	req := map[string]any{"idempotency_key": idem, "os": osName, "tier": tierName}
	if strings.TrimSpace(name) != "" {
		req["name"] = strings.TrimSpace(name)
	}
	if sshKey != "" {
		req["ssh_public_key"] = sshKey
	}
	body, err := client.Post("/microvm/order", req)
	if err != nil {
		return fmt.Errorf("could not order MicroVM: %w", err)
	}
	if jsonOutput {
		env, err := decodeMicroVMEnvelope(body)
		if err == nil {
			fmt.Println(string(env.Data))
		} else {
			fmt.Println(string(body))
		}
		return nil
	}
	var out struct {
		Success bool             `json:"success"`
		Data    microVMOrderData `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return fmt.Errorf("could not read order response: %w", err)
	}
	d := out.Data
	fmt.Printf("Order: %s (%s) · status=%s\n", d.MicroVM.ID, microVMName(d.MicroVM), d.Status)
	if d.Topup != nil && d.Topup.InvoiceURL != "" {
		fmt.Printf("Top-up needed: %d IDR · pay at %s\n", d.Topup.AmountIDR, d.Topup.InvoiceURL)
		fmt.Println("After payment the order provisions automatically; check with: dalang microvm get", d.MicroVM.ID)
		return nil
	}
	fmt.Println("Provisioning started (30-75s). Poll with: dalang microvm get", d.MicroVM.ID)
	return nil
}

func microVMActionSimple(args []string, action string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: dalang microvm %s <id|name>", action)
	}
	client, err := microVMClient()
	if err != nil {
		return err
	}
	mv, err := resolveMicroVM(client, args[0])
	if err != nil {
		return err
	}
	if action == "stop" || action == "restart" {
		if err := requireConfirmation(fmt.Sprintf("%s MicroVM %s? Metered billing is settled on stop.", strings.Title(action), microVMName(mv))); err != nil {
			return err
		}
	}
	if action == "start" {
		if err := requireConfirmation(fmt.Sprintf("Start MicroVM %s? Billing resumes at NET 1000 IDR/hour; wallet must hold a positive balance (> Rp0).", microVMName(mv))); err != nil {
			return err
		}
	}
	return microVMActionCall(client, mv.ID, action, map[string]any{})
}

func microVMDeleteCmd(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: dalang microvm delete <id|name> [--yes]")
	}
	client, err := microVMClient()
	if err != nil {
		return err
	}
	mv, err := resolveMicroVM(client, args[0])
	if err != nil {
		return err
	}
	if err := requireConfirmation(fmt.Sprintf("Destroy MicroVM %s (%s)? This settles metered billing and cannot be undone.", microVMName(mv), mv.ID)); err != nil {
		return err
	}
	return microVMActionCall(client, mv.ID, "delete", map[string]any{})
}

func microVMRename(args []string) error {
	if len(args) < 2 {
		return errors.New("usage: dalang microvm rename <id|name> <new-name>")
	}
	client, err := microVMClient()
	if err != nil {
		return err
	}
	mv, err := resolveMicroVM(client, args[0])
	if err != nil {
		return err
	}
	newName := strings.TrimSpace(strings.Join(args[1:], " "))
	if newName == "" {
		return errors.New("new name is required")
	}
	return microVMActionCall(client, mv.ID, "rename", map[string]any{"name": newName})
}

func microVMKey(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: dalang microvm key <id|name> [key-file|-] [--ssh-key KEY] [--clear]")
	}
	var keyInline string
	var clear bool
	fs := newFlags("microvm key")
	fs.StringVar(&keyInline, "ssh-key", "", "")
	fs.BoolVar(&clear, "clear", false, "")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) == 0 {
		return errors.New("usage: dalang microvm key <id|name> [key-file|-] [--ssh-key KEY] [--clear]")
	}
	ref := pos[0]
	key := keyInline
	if len(pos) > 1 && key == "" {
		key, err = readSSHKeyArg(pos[1], "")
		if err != nil {
			return err
		}
	}
	if key == "" && !clear {
		return errors.New("provide an SSH public key file, --ssh-key KEY, or --clear")
	}
	if clear {
		key = ""
	}
	client, err := microVMClient()
	if err != nil {
		return err
	}
	mv, err := resolveMicroVM(client, ref)
	if err != nil {
		return err
	}
	return microVMActionCall(client, mv.ID, "set_ssh_key", map[string]any{"ssh_public_key": key})
}

func microVMActionCall(client *api.Client, id, action string, extra map[string]any) error {
	req := map[string]any{"id": id, "action": action, "idempotency_key": newMicroVMIdemKey()}
	for k, v := range extra {
		req[k] = v
	}
	body, err := client.Post("/microvm/action", req)
	if err != nil {
		return fmt.Errorf("microvm %s failed: %w", action, err)
	}
	if jsonOutput {
		env, err := decodeMicroVMEnvelope(body)
		if err == nil {
			fmt.Println(string(env.Data))
		} else {
			fmt.Println(string(body))
		}
		return nil
	}
	var out struct {
		Success bool              `json:"success"`
		Message string            `json:"message"`
		Data    microVMActionData `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return fmt.Errorf("could not read action response: %w", err)
	}
	fmt.Printf("%s: %s · status=%s\n", strings.Title(action), microVMName(out.Data.MicroVM), out.Data.MicroVM.Status)
	if out.Data.Billing != nil {
		fmt.Printf("Billing: %d s · NET %d IDR · gross %d IDR · charged=%v\n", out.Data.Billing.Seconds, out.Data.Billing.NetIDR, out.Data.Billing.GrossIDR, out.Data.Billing.Charged)
	}
	if action == "delete" {
		return nil
	}
	return nil
}

func microVMSSH(args []string) error {
	var keyFile, user string
	var portOverride int
	fs := newFlags("microvm ssh")
	fs.StringVar(&keyFile, "key", "", "")
	fs.StringVar(&user, "user", "root", "")
	fs.IntVar(&portOverride, "port", 0, "")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) == 0 {
		return errors.New("usage: dalang microvm ssh <id|name> [--key PATH] [--user root] [--port PORT]")
	}
	client, err := microVMClient()
	if err != nil {
		return err
	}
	mv, err := resolveMicroVM(client, pos[0])
	if err != nil {
		return err
	}
	if !strings.EqualFold(mv.Status, "running") {
		return fmt.Errorf("MicroVM '%s' is not running (status: %s); start it first", microVMName(mv), mv.Status)
	}
	if mv.SSHHost == "" || mv.SSHPort == 0 {
		return errors.New("MicroVM has no SSH address yet; try again once it is running")
	}
	port := mv.SSHPort
	if portOverride > 0 {
		port = portOverride
	}
	sshArgs := []string{"-p", fmt.Sprintf("%d", port)}
	if keyFile != "" {
		sshArgs = append(sshArgs, "-i", keyFile, "-o", "IdentitiesOnly=yes")
	}
	sshArgs = append(sshArgs, fmt.Sprintf("%s@%s", user, mv.SSHHost))
	if jsonOutput {
		emitJSON(map[string]any{"id": mv.ID, "host": mv.SSHHost, "port": port, "user": user, "command": append([]string{"ssh"}, sshArgs...)})
		return nil
	}
	say("Connecting: ssh %s", strings.Join(sshArgs, " "))
	cmd := exec.Command("ssh", sshArgs...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ssh failed: %w", err)
	}
	return nil
}

func microVMShell(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: dalang microvm shell <id|name>")
	}
	client, err := microVMClient()
	if err != nil {
		return err
	}
	mv, err := resolveMicroVM(client, args[0])
	if err != nil {
		return err
	}
	target := shellTarget{Kind: "microvm", ID: mv.ID, Name: microVMName(mv), Status: mv.Status}
	return connectServiceTerminal(&target, "shell")
}

func microVMUsage(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: dalang microvm usage <id|name>")
	}
	client, err := microVMClient()
	if err != nil {
		return err
	}
	mv, err := resolveMicroVM(client, args[0])
	if err != nil {
		return err
	}
	body, err := client.Get("/microvm/usage?id=" + url.QueryEscape(mv.ID))
	if err != nil {
		return fmt.Errorf("could not read MicroVM usage: %w", err)
	}
	if jsonOutput {
		env, err := decodeMicroVMEnvelope(body)
		if err == nil {
			fmt.Println(string(env.Data))
		} else {
			fmt.Println(string(body))
		}
		return nil
	}
	var out struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return fmt.Errorf("could not read usage response: %w", err)
	}
	for k, v := range out.Data {
		fmt.Printf("%-24s %v\n", k, v)
	}
	return nil
}

func printMicroVMHelp() {
	fmt.Printf(`%sdalang microvm%s - Order and manage MicroVM BloodOS

%sUSAGE:%s
    dalang microvm <command> ...

%sCOMMANDS:%s
    list (ls)                 List your MicroVMs
    catalog                   Plan, OS options (bleedos/wayangos/klenikos/nixos), price, capacity, wallet and top-up rule
    get <id|name>             Details: status, IPv6, web URL, SSH, key, billing
    order [--name N] [--os bleedos|wayangos|klenikos|nixos] [--ssh-key-file PATH] [--yes]
                              Order the fixed plan; choose OS (default bleedos)
    start <id|name>           Start a stopped VM
    stop <id|name>            Stop a running VM (settles metered billing)
    restart <id|name>         Restart a running VM
    rename <id|name> <name>   Change display name
    key <id|name> [file|-] [--ssh-key KEY] [--clear]
                              Set, rotate or clear the root SSH public key
    ssh <id|name> [--key PATH] [--user root]
                              Open SSH (public key only) into a running VM
    shell <id|name>           Open the serial-console terminal via the API
    usage <id|name>           CPU/memory usage of one VM
    delete <id|name>          Destroy a VM (settles billing; irreversible)
    catalog                   Show plan, price, capacity and wallet state

%sNOTES:%s
    - Ordering and start need any positive wallet balance (at least Rp1); a zero
      balance returns a 50000 IDR top-up invoice URL and provisions automatically
      after payment.
    - OS choice: bleedos (default, BloodyKernel, IPv4-only guest stack),
      wayangos (WayangOS 1.0.33 Linux), klenikos (KlenikOS 15.2 FreeBSD), or
      nixos (NixOS 25.11 Linux). wayangos, klenikos and nixos support direct public IPv6.
    - Public web access is shared IPv4 via https://<ipv4_web_hostname>/; IPv6 is
      one /128 per VM when ipv6_ready=true (WayangOS). Never promise arbitrary IPv4 ports.
    - SSH connects to ssh_host:ssh_port (usually ssh.microvm.dalang.io:22000+).
    - Use --json for machine-readable output; paid/destructive actions need --yes
      when stdin is not a terminal.
`, colorCyan, colorReset, colorYellow, colorReset, colorYellow, colorReset, colorYellow, colorReset)
}
