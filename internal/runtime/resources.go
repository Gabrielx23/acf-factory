package runtime

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	LabelManaged       = "acf.factory.managed"
	LabelClient        = "acf.factory.client"
	LabelKind          = "acf.factory.kind"
	LabelHarness       = "acf.factory.harness"
	LabelOverlay       = "acf.factory.overlay"
	KindLogin          = "login"
	KindCache          = "cache"
	KindOverlay        = "overlay"
	KindClientInternal = "client-internal"
)

var (
	ErrInvalidResourceSpec = errors.New("invalid client resource spec")
	ErrResourceDrift       = errors.New("container resource drift or collision")

	clientIDRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	volumeNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,127}$`)
	overlayKeyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	phase1Harns  = []string{"claude", "agy"}
)

type ClientResourceSpec struct {
	ClientID     string
	LoginVolumes map[string]string
	Overlays     []string
}

type ClientResources struct {
	ClientID     string            `json:"client_id"`
	LoginVolumes map[string]string `json:"login_volumes"`
	CacheVolume  string            `json:"cache_volume"`
	Overlays     map[string]string `json:"overlays,omitempty"`
	NetworkName  string            `json:"network_name"`
	NetworkID    string            `json:"network_id"`
}

type RemoveOptions struct{ IncludeLoginVolumes bool }

type EngineClient struct {
	info EngineInfo
	http *http.Client
}

type volumeObj struct {
	Name   string            `json:"Name"`
	Labels map[string]string `json:"Labels"`
}

type networkObj struct {
	ID, Name, Driver     string
	Internal, EnableIPv6 bool
	Labels               map[string]string
	Containers           map[string]any
}

func NewEngineClient(info EngineInfo) (*EngineClient, error) {
	netw, addr, canonical, err := parseEngineEndpoint(info.SocketPath)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid socket path %q: %w", ErrEngineUnavailable, info.SocketPath, err)
	}
	info.SocketPath = canonical
	tr := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, netw, addr)
		},
	}
	return &EngineClient{info: info, http: &http.Client{Transport: tr, Timeout: 15 * time.Second}}, nil
}

func (c *EngineClient) checkReady() error {
	if c == nil || c.http == nil || strings.TrimSpace(c.info.SocketPath) == "" {
		return fmt.Errorf("%w: engine client not initialized", ErrEngineUnavailable)
	}
	return nil
}

func planResources(spec ClientResourceSpec) (ClientResources, []string, error) {
	if !clientIDRe.MatchString(spec.ClientID) {
		return ClientResources{}, nil, fmt.Errorf("%w: invalid client id %q", ErrInvalidResourceSpec, spec.ClientID)
	}
	for h := range spec.LoginVolumes {
		if !slices.Contains(phase1Harns, h) {
			return ClientResources{}, nil, fmt.Errorf("%w: unsupported harness %q", ErrInvalidResourceSpec, h)
		}
	}
	res := ClientResources{
		ClientID: spec.ClientID, LoginVolumes: make(map[string]string, 2),
		CacheVolume: "acf-cache-" + spec.ClientID, NetworkName: "acf-net-" + spec.ClientID,
	}
	used := map[string]bool{res.CacheVolume: true}
	var slugs []string
	if len(spec.Overlays) > 0 {
		res.Overlays = make(map[string]string, len(spec.Overlays))
		for _, k := range spec.Overlays {
			if !overlayKeyRe.MatchString(k) {
				return ClientResources{}, nil, fmt.Errorf("%w: invalid overlay key %q", ErrInvalidResourceSpec, k)
			}
			if _, ok := res.Overlays[k]; !ok {
				v := "acf-overlay-" + spec.ClientID + "-" + k
				res.Overlays[k], used[v] = v, true
				slugs = append(slugs, k)
			}
		}
		slices.Sort(slugs)
	}
	for _, h := range phase1Harns {
		v, ok := spec.LoginVolumes[h]
		if !ok {
			v = "login-" + spec.ClientID + "-" + h
		} else if !volumeNameRe.MatchString(v) || strings.Contains(v, "..") {
			return ClientResources{}, nil, fmt.Errorf("%w: invalid login volume %q for harness %q", ErrInvalidResourceSpec, v, h)
		}
		if used[v] {
			return ClientResources{}, nil, fmt.Errorf("%w: login volume %q collides with another resource", ErrInvalidResourceSpec, v)
		}
		used[v], res.LoginVolumes[h] = true, v
	}
	return res, slugs, nil
}

func (c *EngineClient) EnsureClientResources(ctx context.Context, spec ClientResourceSpec) (ClientResources, error) {
	if err := c.checkReady(); err != nil {
		return ClientResources{}, err
	}
	res, slugs, err := planResources(spec)
	if err != nil {
		return ClientResources{}, err
	}
	for _, h := range phase1Harns {
		lbls := map[string]string{LabelManaged: "true", LabelClient: res.ClientID, LabelKind: KindLogin, LabelHarness: h}
		if err := c.ensureVolume(ctx, res.LoginVolumes[h], lbls, false); err != nil {
			return ClientResources{}, err
		}
	}
	if err := c.ensureVolume(ctx, res.CacheVolume, map[string]string{LabelManaged: "true", LabelClient: res.ClientID, LabelKind: KindCache}, true); err != nil {
		return ClientResources{}, err
	}
	for _, slug := range slugs {
		lbls := map[string]string{LabelManaged: "true", LabelClient: res.ClientID, LabelKind: KindOverlay, LabelOverlay: slug}
		if err := c.ensureVolume(ctx, res.Overlays[slug], lbls, true); err != nil {
			return ClientResources{}, err
		}
	}
	if res.NetworkID, err = c.ensureNetwork(ctx, res.NetworkName, res.ClientID); err != nil {
		return ClientResources{}, err
	}
	return res, nil
}

func (c *EngineClient) ensureVolume(ctx context.Context, name string, want map[string]string, strictClient bool) error {
	var cur volumeObj
	code, err := c.doJSON(ctx, http.MethodGet, "/volumes/"+url.PathEscape(name), nil, &cur)
	if err != nil {
		return err
	}
	if code == http.StatusOK {
		return checkVolumeLabels(name, cur.Labels, want, strictClient)
	}
	if code != http.StatusNotFound {
		return fmt.Errorf("inspect volume %q: unexpected HTTP %d", name, code)
	}
	code, err = c.doJSON(ctx, http.MethodPost, "/volumes/create", volumeObj{Name: name, Labels: want}, &cur)
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusCreated {
		return fmt.Errorf("create volume %q: unexpected HTTP %d", name, code)
	}
	return checkVolumeLabels(name, cur.Labels, want, strictClient)
}

func checkVolumeLabels(name string, got, want map[string]string, strictClient bool) error {
	if got[LabelManaged] != "true" || got[LabelKind] != want[LabelKind] {
		return fmt.Errorf("%w: volume %q unmanaged or wrong kind (managed=%q kind=%q, want %q)", ErrResourceDrift, name, got[LabelManaged], got[LabelKind], want[LabelKind])
	}
	if strictClient && got[LabelClient] != want[LabelClient] {
		return fmt.Errorf("%w: volume %q belongs to client %q, want %q", ErrResourceDrift, name, got[LabelClient], want[LabelClient])
	}
	if h := want[LabelHarness]; h != "" && got[LabelHarness] != h {
		return fmt.Errorf("%w: login volume %q harness=%q, want %q", ErrResourceDrift, name, got[LabelHarness], h)
	}
	if o := want[LabelOverlay]; o != "" && got[LabelOverlay] != o {
		return fmt.Errorf("%w: overlay volume %q overlay=%q, want %q", ErrResourceDrift, name, got[LabelOverlay], o)
	}
	if s := want[LabelService]; s != "" && got[LabelService] != s {
		return fmt.Errorf("%w: service volume %q service=%q, want %q", ErrResourceDrift, name, got[LabelService], s)
	}
	if s := want[LabelSession]; s != "" && got[LabelSession] != s {
		return fmt.Errorf("%w: volume %q session=%q, want %q", ErrResourceDrift, name, got[LabelSession], s)
	}
	return nil
}

func (c *EngineClient) ensureNetwork(ctx context.Context, name, clientID string) (string, error) {
	var cur networkObj
	code, err := c.doJSON(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil, &cur)
	if err != nil {
		return "", err
	}
	if code == http.StatusOK {
		if !cur.Internal || cur.EnableIPv6 || cur.Driver != "bridge" || !isManagedNet(cur.Labels, clientID) || cur.ID == "" {
			return "", fmt.Errorf("%w: network %q failed safety check (id=%q driver=%q internal=%t ipv6=%t managed=%q kind=%q client=%q)",
				ErrResourceDrift, name, cur.ID, cur.Driver, cur.Internal, cur.EnableIPv6, cur.Labels[LabelManaged], cur.Labels[LabelKind], cur.Labels[LabelClient])
		}
		return cur.ID, nil
	}
	if code != http.StatusNotFound {
		return "", fmt.Errorf("inspect network %q: unexpected HTTP %d", name, code)
	}
	req := struct {
		Name, Driver                         string
		CheckDuplicate, Internal, EnableIPv6 bool
		Labels                               map[string]string
	}{name, "bridge", true, true, false, map[string]string{LabelManaged: "true", LabelClient: clientID, LabelKind: KindClientInternal}}
	var created struct {
		ID string `json:"Id"`
	}
	if code, err = c.doJSON(ctx, http.MethodPost, "/networks/create", req, &created); err != nil {
		return "", err
	}
	if (code != http.StatusOK && code != http.StatusCreated) || created.ID == "" {
		return "", fmt.Errorf("create network %q: HTTP %d id=%q", name, code, created.ID)
	}
	return created.ID, nil
}

func isManagedNet(l map[string]string, clientID string) bool {
	return l[LabelManaged] == "true" && l[LabelKind] == KindClientInternal && l[LabelClient] == clientID
}

func (c *EngineClient) RemoveClientResources(ctx context.Context, clientID string, opts RemoveOptions) error {
	if err := c.checkReady(); err != nil {
		return err
	}
	if !clientIDRe.MatchString(clientID) {
		return fmt.Errorf("%w: invalid client id %q", ErrInvalidResourceSpec, clientID)
	}
	netName, removeNet := "acf-net-"+clientID, false
	var curNet networkObj
	code, err := c.doJSON(ctx, http.MethodGet, "/networks/"+url.PathEscape(netName), nil, &curNet)
	if err != nil {
		return err
	}
	if code == http.StatusOK {
		if !isManagedNet(curNet.Labels, clientID) {
			return fmt.Errorf("%w: refusing to remove unmanaged or foreign network %q", ErrResourceDrift, netName)
		}
		removeNet = true
	} else if code != http.StatusNotFound {
		return fmt.Errorf("inspect network %q: unexpected HTTP %d", netName, code)
	}

	vols := map[string]bool{}
	checks := [][2]string{{"acf-cache-" + clientID, KindCache}}
	if opts.IncludeLoginVolumes {
		for _, h := range phase1Harns {
			checks = append(checks, [2]string{"login-" + clientID + "-" + h, KindLogin})
		}
	}
	for _, ch := range checks {
		var v volumeObj
		if code, err = c.doJSON(ctx, http.MethodGet, "/volumes/"+url.PathEscape(ch[0]), nil, &v); err != nil {
			return err
		}
		if code == http.StatusOK {
			if err := checkVolumeLabels(ch[0], v.Labels, map[string]string{LabelClient: clientID, LabelKind: ch[1]}, true); err != nil {
				return err
			}
			vols[ch[0]] = true
		} else if code != http.StatusNotFound {
			return fmt.Errorf("inspect volume %q: unexpected HTTP %d", ch[0], code)
		}
	}
	filterJSON, _ := json.Marshal(map[string][]string{"label": {LabelManaged + "=true", LabelClient + "=" + clientID}})
	var listed struct{ Volumes []volumeObj }
	if code, err = c.doJSON(ctx, http.MethodGet, "/volumes?filters="+url.QueryEscape(string(filterJSON)), nil, &listed); err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("list volumes for client %q: unexpected HTTP %d", clientID, code)
	}
	for _, v := range listed.Volumes {
		if v.Name != "" && v.Labels[LabelManaged] == "true" && v.Labels[LabelClient] == clientID &&
			(v.Labels[LabelKind] == KindCache || v.Labels[LabelKind] == KindOverlay || (opts.IncludeLoginVolumes && v.Labels[LabelKind] == KindLogin)) {
			vols[v.Name] = true
		}
	}
	if removeNet {
		if err := c.deleteResource(ctx, "/networks/"+url.PathEscape(cmp.Or(curNet.ID, netName)), "network", netName); err != nil {
			return err
		}
	}
	for _, n := range slices.Sorted(maps.Keys(vols)) {
		if err := c.deleteResource(ctx, "/volumes/"+url.PathEscape(n), "volume", n); err != nil {
			return err
		}
	}
	return nil
}

func (c *EngineClient) deleteResource(ctx context.Context, path, kind, name string) error {
	code, err := c.doJSON(ctx, http.MethodDelete, path, nil, nil)
	if err == nil && code != http.StatusOK && code != http.StatusNoContent && code != http.StatusNotFound {
		return fmt.Errorf("remove %s %q: unexpected HTTP %d", kind, name, code)
	}
	return err
}

func (c *EngineClient) doJSON(ctx context.Context, method, path string, reqBody, dst any) (int, error) {
	var body io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, body)
	if err != nil {
		return 0, err
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%w: %s %s: %w", ErrEngineUnavailable, method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusNotFound {
		var msg struct{ Message string }
		_ = json.Unmarshal(raw, &msg)
		return resp.StatusCode, fmt.Errorf("docker API %s %s: HTTP %d (%s)", method, path, resp.StatusCode, cmp.Or(strings.TrimSpace(msg.Message), strings.TrimSpace(string(raw))))
	}
	if dst != nil && len(bytes.TrimSpace(raw)) > 0 && resp.StatusCode != http.StatusNotFound {
		if err := json.Unmarshal(raw, dst); err != nil {
			return resp.StatusCode, fmt.Errorf("decode %s %s: %w", method, path, err)
		}
	}
	return resp.StatusCode, nil
}
