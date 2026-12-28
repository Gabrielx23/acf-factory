package egress

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const maxControlBodyBytes = 1 << 20

// HealthStatus is returned by GET /v1/health on the control socket.
type HealthStatus struct {
	OK         bool  `json:"ok"`
	Clients    int   `json:"clients"`
	DNSLookups int64 `json:"dns_lookups"`
}

type setClientReq struct {
	Allowlist  []string `json:"allowlist"`
	HostPorts  []int    `json:"host_ports,omitempty"`
	ListenAddr string   `json:"listen_addr,omitempty"`
}

type clientsResp struct {
	Clients []ClientEndpoint `json:"clients"`
}

type eventsResp struct {
	Events []BlockedEvent `json:"events"`
}

type errResp struct {
	Error string `json:"error"`
}

// ControlServer serves the internal Unix-socket API managing a Proxy.
type ControlServer struct {
	socketPath string
	ln         net.Listener
	srv        *http.Server
	proxy      *Proxy
}

// NewControlServer binds a Unix socket at socketPath and serves control endpoints for proxy.
func NewControlServer(socketPath string, proxy *Proxy) (*ControlServer, error) {
	if strings.TrimSpace(socketPath) == "" || proxy == nil {
		return nil, errors.New("control server requires non-empty socketPath and proxy")
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o700); err != nil {
		return nil, fmt.Errorf("create control socket dir: %w", err)
	}
	if fi, err := os.Lstat(socketPath); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("refusing to overwrite non-socket file %q", socketPath)
		}
		if err := os.Remove(socketPath); err != nil {
			return nil, fmt.Errorf("remove stale socket %q: %w", socketPath, err)
		}
	}
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("listen control socket %q: %w", socketPath, err)
	}
	if err := os.Chmod(socketPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(socketPath)
		return nil, fmt.Errorf("chmod control socket: %w", err)
	}

	cs := &ControlServer{socketPath: socketPath, ln: ln, proxy: proxy}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/health", cs.handleHealth)
	mux.HandleFunc("/v1/clients", cs.handleClients)
	mux.HandleFunc("/v1/clients/", cs.handleClientByID)
	mux.HandleFunc("/v1/events", cs.handleEvents)

	cs.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	go func() { _ = cs.srv.Serve(ln) }()
	return cs, nil
}

// Close shuts down the control server and removes its Unix socket.
func (cs *ControlServer) Close(ctx context.Context) error {
	err := cs.srv.Shutdown(ctx)
	_ = os.Remove(cs.socketPath)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (cs *ControlServer) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errResp{Error: "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, HealthStatus{
		OK:         true,
		Clients:    len(cs.proxy.Clients()),
		DNSLookups: cs.proxy.DNSLookups(),
	})
}

func (cs *ControlServer) handleClients(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errResp{Error: "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, clientsResp{Clients: cs.proxy.Clients()})
}

func (cs *ControlServer) handleClientByID(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/v1/clients/")
	if id == "" || strings.Contains(id, "/") {
		writeJSON(w, http.StatusNotFound, errResp{Error: "not found"})
		return
	}
	switch r.Method {
	case http.MethodPut:
		var req setClientReq
		dec := json.NewDecoder(io.LimitReader(r.Body, maxControlBodyBytes))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, errResp{Error: fmt.Sprintf("invalid json: %v", err)})
			return
		}
		ep, err := cs.proxy.SetClientWithHostPorts(id, req.Allowlist, req.HostPorts, req.ListenAddr)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errResp{Error: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, ep)
	case http.MethodDelete:
		if err := cs.proxy.RemoveClient(id); err != nil {
			code := http.StatusBadRequest
			if errors.Is(err, ErrClientNotFound) {
				code = http.StatusNotFound
			}
			writeJSON(w, code, errResp{Error: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"removed": true})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, errResp{Error: "method not allowed"})
	}
}

func (cs *ControlServer) handleEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, errResp{Error: "method not allowed"})
		return
	}
	clientID := r.URL.Query().Get("client")
	if clientID != "" {
		if err := ValidateClientID(clientID); err != nil {
			writeJSON(w, http.StatusBadRequest, errResp{Error: err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, eventsResp{Events: cs.proxy.BlockedEvents(clientID)})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ControlClient talks to a ControlServer over its Unix socket.
type ControlClient struct {
	httpClient *http.Client
}

// NewControlClient creates a Unix-socket client for a running factory-egress control server.
func NewControlClient(socketPath string) *ControlClient {
	tr := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", socketPath)
		},
	}
	return &ControlClient{httpClient: &http.Client{Transport: tr, Timeout: 10 * time.Second}}
}

func (c *ControlClient) Health(ctx context.Context) (HealthStatus, error) {
	var out HealthStatus
	err := c.doJSON(ctx, http.MethodGet, "/v1/health", nil, &out)
	return out, err
}

func (c *ControlClient) SetClient(ctx context.Context, clientID string, allowlist []string, listenAddr string) (ClientEndpoint, error) {
	return c.SetClientWithHostPorts(ctx, clientID, allowlist, nil, listenAddr)
}

func (c *ControlClient) SetClientWithHostPorts(ctx context.Context, clientID string, allowlist []string, hostPorts []int, listenAddr string) (ClientEndpoint, error) {
	var out ClientEndpoint
	err := c.doJSON(ctx, http.MethodPut, "/v1/clients/"+url.PathEscape(clientID), setClientReq{
		Allowlist:  allowlist,
		HostPorts:  hostPorts,
		ListenAddr: listenAddr,
	}, &out)
	return out, err
}

func (c *ControlClient) RemoveClient(ctx context.Context, clientID string) error {
	return c.doJSON(ctx, http.MethodDelete, "/v1/clients/"+url.PathEscape(clientID), nil, nil)
}

func (c *ControlClient) Clients(ctx context.Context) ([]ClientEndpoint, error) {
	var out clientsResp
	if err := c.doJSON(ctx, http.MethodGet, "/v1/clients", nil, &out); err != nil {
		return nil, err
	}
	return out.Clients, nil
}

func (c *ControlClient) BlockedEvents(ctx context.Context, clientID string) ([]BlockedEvent, error) {
	path := "/v1/events"
	if clientID != "" {
		path += "?client=" + url.QueryEscape(clientID)
	}
	var out eventsResp
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Events, nil
}

func (c *ControlClient) doJSON(ctx context.Context, method, path string, body any, dst any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://egress"+path, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var er errResp
		_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&er)
		if er.Error != "" {
			return fmt.Errorf("control API %s %s: HTTP %d: %s", method, path, resp.StatusCode, er.Error)
		}
		return fmt.Errorf("control API %s %s: HTTP %d", method, path, resp.StatusCode)
	}
	if dst != nil {
		return json.NewDecoder(io.LimitReader(resp.Body, maxControlBodyBytes)).Decode(dst)
	}
	return nil
}
