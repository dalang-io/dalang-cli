package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dalang-io/dalang-cli/internal/config"
	"github.com/dalang-io/dalang-cli/internal/tunnel"
)

const defaultMCPTunnelAssignTimeout = 20 * time.Second

type mcpTunnelEntry struct {
	ID string

	mu            sync.Mutex
	URL           string
	Label         string
	LocalURL      string
	ExpiresAt     string
	Authenticated bool
	LastError     string

	client    *tunnel.Client
	cancel    context.CancelFunc
	done      chan struct{}
	runErr    error
	connected atomic.Bool
	requests  atomic.Int64
}

type mcpTunnelInfo struct {
	ID            string `json:"id"`
	URL           string `json:"url"`
	Label         string `json:"label"`
	LocalURL      string `json:"local_url"`
	Authenticated bool   `json:"authenticated"`
	Connected     bool   `json:"connected"`
	Requests      int64  `json:"requests"`
	ExpiresAt     string `json:"expires_at,omitempty"`
	LastError     string `json:"last_error,omitempty"`
}

type mcpTunnelManager struct {
	mu        sync.Mutex
	entries   map[string]*mcpTunnelEntry
	order     []string
	seq       int
	closed    bool
	newClient func(tunnel.Options) (*tunnel.Client, error)

	errOut        io.Writer
	logMu         sync.Mutex
	assignTimeout time.Duration

	ctx    context.Context
	cancel context.CancelFunc
}

func newMCPTunnelManager(errOut io.Writer, factory func(tunnel.Options) (*tunnel.Client, error)) *mcpTunnelManager {
	ctx, cancel := context.WithCancel(context.Background())
	return &mcpTunnelManager{
		entries:       map[string]*mcpTunnelEntry{},
		newClient:     factory,
		errOut:        errOut,
		assignTimeout: defaultMCPTunnelAssignTimeout,
		ctx:           ctx,
		cancel:        cancel,
	}
}

func (m *mcpTunnelManager) logf(format string, args ...any) {
	if m.errOut == nil {
		return
	}
	m.logMu.Lock()
	defer m.logMu.Unlock()
	fmt.Fprintf(m.errOut, format+"\n", args...)
}

func (m *mcpTunnelManager) start(args map[string]any) (any, error) {
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return nil, errors.New("MCP server is shutting down")
	}

	localRaw, err := mcpStringArg(args, "local_url", true)
	if err != nil {
		return nil, err
	}
	localURL, err := tunnel.NormalizeLocalURL(localRaw)
	if err != nil {
		return nil, err
	}

	sub, err := mcpStringArg(args, "subdomain", false)
	if err != nil {
		return nil, err
	}
	label := ""
	reclaimToken := ""
	if sub != "" {
		label, err = tunnel.NormalizeLabel(sub)
		if err != nil {
			return nil, err
		}
		if ticket, ok := config.GetTunnelReclaim(label); ok {
			reclaimToken = ticket.ReclaimToken
			m.logf("tunnel: found a reclaim token for %s", label)
		} else {
			m.logf("tunnel: no reclaim token for %q on this machine; asking the server anyway", label)
		}
	}

	serverArg, err := mcpStringArg(args, "server_url", false)
	if err != nil {
		return nil, err
	}
	serverURL := tunnel.DefaultServerURL
	if env := os.Getenv("DALANG_TUNNEL_URL"); env != "" {
		serverURL = tunnel.ControlURL(env)
	}
	if serverArg != "" {
		serverURL = tunnel.ControlURL(serverArg)
	}

	token := ""
	if creds, cerr := config.LoadCredentials(); cerr == nil {
		token = creds.AccessToken
	}

	version := Version
	if version == "" {
		version = "dev"
	}
	clientName := "dalang-cli/" + version

	// Try with the stored login first (if any), retrying anonymously when the
	// server refuses an implicit token, exactly like `dalang tunnel`.
	for attempt := 0; attempt < 2; attempt++ {
		useToken := token
		if attempt == 1 {
			useToken = ""
		}

		e := &mcpTunnelEntry{
			LocalURL:      localURL,
			Authenticated: useToken != "",
		}
		assignedCh := make(chan tunnel.Assigned, 1)

		opts := tunnel.Options{
			ServerURL:      serverURL,
			LocalURL:       localURL,
			Token:          useToken,
			RequestedLabel: label,
			ReclaimToken:   reclaimToken,
			ClientName:     clientName,
			Events: tunnel.Events{
				OnAssigned: func(a tunnel.Assigned) {
					e.mu.Lock()
					e.URL = a.URL
					e.Label = a.Label
					e.ExpiresAt = a.ExpiresAt
					e.connected.Store(true)
					e.mu.Unlock()
					m.saveReclaim(a)
					select {
					case assignedCh <- a:
					default:
					}
				},
				OnNotice: func(n tunnel.Notice) {
					m.logf("tunnel: notice %s: %s", n.Code, n.Message)
				},
				OnRequest: func(req tunnel.Request, res tunnel.Result) {
					e.requests.Add(1)
					m.logf("tunnel: %s %s -> %d", req.Method, req.Path, res.Status)
				},
				OnReconnect: func(attempt int, delay time.Duration, cause error) {
					m.logf("tunnel: reconnecting in %s (attempt %d): %v", delay.Round(time.Second), attempt, cause)
				},
				OnDown: func(down time.Duration, cause error) {
					m.logf("tunnel: disconnected for %s: %v", down.Round(time.Second), cause)
				},
				OnRecovered: func(down time.Duration) {
					m.logf("tunnel: reconnected after %s", down.Round(time.Second))
				},
				OnShutdown: func(sd tunnel.Shutdown) {
					m.logf("tunnel: server shutdown (%s): %s", sd.Reason, sd.Message)
				},
				OnDebug: func(format string, args ...any) {
					if VerboseOutput {
						m.logf(format, args...)
					}
				},
			},
		}

		client, err := m.newClient(opts)
		if err != nil {
			return nil, err
		}

		ctx, cancel := context.WithCancel(m.ctx)
		e.client = client
		e.cancel = cancel
		e.done = make(chan struct{})
		go m.runEntry(ctx, e)

		timer := time.NewTimer(m.assignTimeout)
		select {
		case <-assignedCh:
			timer.Stop()
			if err := m.register(e); err != nil {
				cancel()
				<-e.done
				return nil, err
			}
			info := e.info()
			m.logf("tunnel: %s started %s -> %s", info.ID, info.URL, info.LocalURL)
			return info, nil

		case <-e.done:
			timer.Stop()
			if attempt == 0 && useToken != "" && shouldRetryAnonymously(e.runErr, true) {
				m.logf("tunnel: saved login was rejected; falling back to an anonymous tunnel (2 hours instead of 8)")
				cancel()
				continue
			}
			return nil, mcpTunnelRunError(e.runErr, label)

		case <-timer.C:
			cancel()
			<-e.done
			return nil, fmt.Errorf("timed out after %s waiting for the tunnel server to assign an address", m.assignTimeout)

		case <-m.ctx.Done():
			timer.Stop()
			cancel()
			<-e.done
			return nil, errors.New("MCP server is shutting down")
		}
	}
	return nil, errors.New("could not start tunnel")
}

func (m *mcpTunnelManager) runEntry(ctx context.Context, e *mcpTunnelEntry) {
	err := e.client.Run(ctx)

	e.mu.Lock()
	label := e.Label
	e.LastError = ""
	if err != nil && !errors.Is(err, context.Canceled) {
		e.LastError = err.Error()
	}
	e.mu.Unlock()
	e.runErr = err
	e.connected.Store(false)

	if label != "" {
		if rerr := config.RefreshTunnelReclaimDeadline(label, time.Now()); rerr != nil {
			m.logf("tunnel: could not refresh reclaim deadline for %s: %v", label, rerr)
		}
	}
	var fatal *tunnel.FatalError
	if errors.As(err, &fatal) && fatal.Code == tunnel.CodeLabelExpired && label != "" {
		if derr := config.DeleteTunnelReclaim(label); derr != nil {
			m.logf("tunnel: could not drop stale reclaim token for %s: %v", label, derr)
		}
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		m.logf("tunnel: ended: %v", err)
	}
	close(e.done)
}

func (m *mcpTunnelManager) saveReclaim(a tunnel.Assigned) {
	if a.Label == "" || a.ReclaimToken == "" {
		return
	}
	estimate := ""
	if a.ReclaimWindowSeconds > 0 {
		estimate = time.Now().Add(time.Duration(a.ReclaimWindowSeconds) * time.Second).UTC().Format(time.RFC3339)
	}
	err := config.SaveTunnelReclaim(config.TunnelReclaim{
		Label:         a.Label,
		URL:           a.URL,
		ReclaimToken:  a.ReclaimToken,
		WindowSeconds: a.ReclaimWindowSeconds,
		UntilEstimate: estimate,
	})
	if err != nil {
		m.logf("tunnel: could not save reclaim token for %s: %v", a.Label, err)
	}
}

func (m *mcpTunnelManager) register(e *mcpTunnelEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("MCP server is shutting down")
	}
	m.seq++
	e.ID = fmt.Sprintf("tunnel-%d", m.seq)
	m.entries[e.ID] = e
	m.order = append(m.order, e.ID)
	return nil
}

func (e *mcpTunnelEntry) info() mcpTunnelInfo {
	e.mu.Lock()
	defer e.mu.Unlock()
	return mcpTunnelInfo{
		ID:            e.ID,
		URL:           e.URL,
		Label:         e.Label,
		LocalURL:      e.LocalURL,
		Authenticated: e.Authenticated,
		Connected:     e.connected.Load(),
		Requests:      e.requests.Load(),
		ExpiresAt:     e.ExpiresAt,
		LastError:     e.LastError,
	}
}

func (m *mcpTunnelManager) list() any {
	m.mu.Lock()
	entries := make([]*mcpTunnelEntry, 0, len(m.order))
	for _, id := range m.order {
		if e, ok := m.entries[id]; ok {
			entries = append(entries, e)
		}
	}
	m.mu.Unlock()

	out := make([]mcpTunnelInfo, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.info())
	}
	return out
}

func (m *mcpTunnelManager) stopByID(id string) (any, error) {
	if strings.TrimSpace(id) == "" {
		return nil, errors.New("missing required argument \"id\"")
	}
	m.mu.Lock()
	e, ok := m.entries[id]
	if !ok {
		ids := append([]string(nil), m.order...)
		m.mu.Unlock()
		sort.Strings(ids)
		if len(ids) == 0 {
			return nil, fmt.Errorf("no managed tunnel with id %q (no active tunnels)", id)
		}
		return nil, fmt.Errorf("no managed tunnel with id %q (active: %s)", id, strings.Join(ids, ", "))
	}
	m.mu.Unlock()

	e.cancel()
	select {
	case <-e.done:
	case <-time.After(10 * time.Second):
		m.logf("tunnel: timed out waiting for %s to stop", id)
	}

	m.mu.Lock()
	delete(m.entries, id)
	for i, oid := range m.order {
		if oid == id {
			m.order = append(m.order[:i], m.order[i+1:]...)
			break
		}
	}
	m.mu.Unlock()

	info := e.info()
	return map[string]any{
		"id":      id,
		"stopped": true,
		"url":     info.URL,
		"label":   info.Label,
	}, nil
}

func (m *mcpTunnelManager) shutdown() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	entries := make([]*mcpTunnelEntry, 0, len(m.order))
	for _, id := range m.order {
		if e, ok := m.entries[id]; ok {
			entries = append(entries, e)
		}
	}
	m.mu.Unlock()

	m.cancel()
	for _, e := range entries {
		e.cancel()
	}
	for _, e := range entries {
		select {
		case <-e.done:
		case <-time.After(10 * time.Second):
			m.logf("tunnel: timed out stopping %s on shutdown", e.ID)
		}
	}
	return nil
}

func mcpTunnelRunError(err error, label string) error {
	if err == nil {
		return errors.New("tunnel closed before an address was assigned")
	}
	var fatal *tunnel.FatalError
	if errors.As(err, &fatal) {
		return tunnelFatalMessage(fatal, label)
	}
	var unreachable *tunnel.UnreachableError
	if errors.As(err, &unreachable) {
		return tunnelUnreachableMessage(unreachable)
	}
	return err
}
