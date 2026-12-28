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
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	KindCompose        = "compose"
	defaultComposeUser = "65532:65532"
)

var (
	ErrInvalidCompose    = errors.New("invalid compose configuration")
	ErrComposeFailed     = errors.New("compose stack failed")
	composeServiceNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	allowedTopKeys       = map[string]bool{"version": true, "services": true, "volumes": true, "networks": true}
	allowedServiceKeys   = map[string]bool{
		"image": true, "build": true, "command": true, "entrypoint": true, "environment": true,
		"ports": true, "volumes": true, "depends_on": true, "working_dir": true,
		"user": true, "read_only": true, "privileged": true, "security_opt": true,
		"network_mode": true, "pid": true, "ipc": true, "uts": true, "userns_mode": true, "userns": true,
	}
)

type ComposePortSpec struct {
	HostPort, ContainerPort int
	Protocol, HostIP        string
}
type ComposeMountSpec struct {
	Type, Source, Target string
	ReadOnly             bool
}
type ComposeServiceSpec struct {
	Name, Image, BuildContext, Dockerfile, User, WorkingDir string
	Command, Entrypoint, DependsOn                          []string
	Env, Labels                                             map[string]string
	Mounts                                                  []ComposeMountSpec
	Ports                                                   []ComposePortSpec
	MemoryMB, PIDs                                          int
	CPUs                                                    float64
	ReadOnly                                                bool
}
type SanitizedComposeStack struct {
	Services     []ComposeServiceSpec
	NamedVolumes []string
}
type ComposeStackSpec struct {
	ClientID, SessionID, ClientRoot, RepoDir, ComposeFile string
	AllowedHostPorts                                      []int
	MemoryMB, PIDs                                        int
	CPUs                                                  float64
	Exec                                                  func(context.Context, string, []string, string, ...string) ([]byte, error)
}
type ComposeServiceInfo struct {
	ID, Name, ServiceName, ClientID, SessionID, NetworkName, IPAddress, Status string
	Running                                                                    bool
	Labels                                                                     map[string]string
}
type ComposeStackInfo struct {
	ClientID, SessionID, NetworkName string
	Services                         []ComposeServiceInfo
}

// LoadAndValidateComposeStack finds compose.yaml or docker-compose.yml in RepoDir and validates it fail-closed.
func LoadAndValidateComposeStack(spec ComposeStackSpec) (SanitizedComposeStack, error) {
	_, repoRoot, err := validateComposeSpecRoots(spec)
	if err != nil {
		return SanitizedComposeStack{}, err
	}
	cfgPath := strings.TrimSpace(spec.ComposeFile)
	if cfgPath == "" {
		for _, name := range []string{"compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml"} {
			cand := filepath.Join(repoRoot, name)
			if _, statErr := os.Lstat(cand); statErr == nil {
				cfgPath = cand
				break
			}
		}
		if cfgPath == "" {
			return SanitizedComposeStack{}, fmt.Errorf("%w: no compose file in %s", ErrInvalidCompose, repoRoot)
		}
	}
	cfgPath, err = resolvePathWithinRoot(repoRoot, cfgPath, true)
	if err != nil {
		return SanitizedComposeStack{}, fmt.Errorf("%w: compose file: %w", ErrInvalidCompose, err)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return SanitizedComposeStack{}, fmt.Errorf("%w: %w", ErrInvalidCompose, err)
	}
	return ParseAndValidateCompose(raw, spec)
}

// ParseAndValidateCompose parses Compose YAML/JSON and validates every directive fail-closed.
func ParseAndValidateCompose(raw []byte, spec ComposeStackSpec) (SanitizedComposeStack, error) {
	clientRoot, repoRoot, err := validateComposeSpecRoots(spec)
	if err != nil {
		return SanitizedComposeStack{}, err
	}
	doc, err := parseComposeYAML(raw)
	if err != nil {
		return SanitizedComposeStack{}, fmt.Errorf("%w: %w", ErrInvalidCompose, err)
	}
	for k := range doc {
		if !allowedTopKeys[k] {
			return SanitizedComposeStack{}, fmt.Errorf("%w: unsupported top-level key %q", ErrInvalidCompose, k)
		}
	}
	declaredVols, err := validateComposeTopSection(doc["volumes"], true)
	if err != nil {
		return SanitizedComposeStack{}, err
	}
	if _, err := validateComposeTopSection(doc["networks"], false); err != nil {
		return SanitizedComposeStack{}, err
	}
	rawServices, ok := doc["services"].(map[string]any)
	if !ok || len(rawServices) == 0 {
		return SanitizedComposeStack{}, fmt.Errorf("%w: services must be non-empty", ErrInvalidCompose)
	}
	allowedPorts := map[int]bool{}
	for _, p := range spec.AllowedHostPorts {
		allowedPorts[p] = true
	}
	byName := make(map[string]ComposeServiceSpec, len(rawServices))
	for _, name := range slices.Sorted(maps.Keys(rawServices)) {
		svcMap, ok := rawServices[name].(map[string]any)
		if !composeServiceNameRe.MatchString(name) || !ok {
			return SanitizedComposeStack{}, fmt.Errorf("%w: invalid service %q", ErrInvalidCompose, name)
		}
		svc, err := validateComposeService(name, svcMap, spec, clientRoot, repoRoot, declaredVols, allowedPorts)
		if err != nil {
			return SanitizedComposeStack{}, err
		}
		byName[name] = svc
	}
	ordered, err := topoSortComposeServices(byName)
	if err != nil {
		return SanitizedComposeStack{}, err
	}
	vols := make([]string, 0, len(declaredVols))
	for _, v := range slices.Sorted(maps.Keys(declaredVols)) {
		vols = append(vols, "acf-cmp-"+spec.ClientID+"-"+spec.SessionID+"-"+v)
	}
	return SanitizedComposeStack{Services: ordered, NamedVolumes: vols}, nil
}

func validateComposeSpecRoots(spec ComposeStackSpec) (string, string, error) {
	if !clientIDRe.MatchString(spec.ClientID) || !clientIDRe.MatchString(spec.SessionID) {
		return "", "", fmt.Errorf("%w: invalid client or session id", ErrInvalidCompose)
	}
	clientRoot, err := validateClientRootPath(spec.ClientRoot)
	if err != nil {
		return "", "", fmt.Errorf("%w: %w", ErrInvalidCompose, err)
	}
	if err := validateComposeLimits(spec); err != nil {
		return "", "", err
	}
	repoRoot, err := resolvePathWithinRoot(clientRoot, cmp.Or(strings.TrimSpace(spec.RepoDir), clientRoot), true)
	if err != nil {
		return "", "", fmt.Errorf("%w: RepoDir escapes ClientRoot: %w", ErrInvalidCompose, err)
	}
	return clientRoot, repoRoot, nil
}

func validateComposeLimits(spec ComposeStackSpec) error {
	memMB, pids := cmp.Or(spec.MemoryMB, DefaultServiceMemoryMB), cmp.Or(spec.PIDs, defaultServicePIDs)
	if memMB < 6 || memMB > 1<<20 || pids < 0 {
		return fmt.Errorf("%w: memory/PID limits out of bounds", ErrInvalidCompose)
	}
	cpus := spec.CPUs
	if cpus == 0 {
		cpus = defaultServiceCPUs
	}
	if math.IsNaN(cpus) || math.IsInf(cpus, 0) || cpus < 0.01 || cpus > 1024 || int64(math.Round(cpus*1e9)) <= 0 {
		return fmt.Errorf("%w: CPU limit out of bounds", ErrInvalidCompose)
	}
	return nil
}

func validateComposeTopSection(raw any, isVol bool) (map[string]bool, error) {
	out := map[string]bool{}
	if raw == nil {
		return out, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: top-level section must be mapping", ErrInvalidCompose)
	}
	for k, v := range m {
		if !composeServiceNameRe.MatchString(k) {
			return nil, fmt.Errorf("%w: invalid name %q", ErrInvalidCompose, k)
		}
		if v != nil {
			sub, ok := v.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("%w: %q must be mapping", ErrInvalidCompose, k)
			}
			for sk, sv := range sub {
				switch sk {
				case "external":
					if sv != nil && sv != false {
						return nil, fmt.Errorf("%w: forbidden option %q on %q", ErrInvalidCompose, sk, k)
					}
				case "driver":
					if sv != nil {
						s, ok := sv.(string)
						if !ok || (s != "" && ((isVol && s != "local") || (!isVol && s != "bridge"))) {
							return nil, fmt.Errorf("%w: forbidden driver %v on %q", ErrInvalidCompose, sv, k)
						}
					}
				case "internal":
					if isVol {
						return nil, fmt.Errorf("%w: forbidden option %q on %q", ErrInvalidCompose, sk, k)
					}
					if sv != nil {
						if _, ok := sv.(bool); !ok {
							return nil, fmt.Errorf("%w: internal on %q must be bool", ErrInvalidCompose, k)
						}
					}
				case "labels":
					if err := validateComposeLabels(sv); err != nil {
						return nil, fmt.Errorf("%w: labels on %q: %w", ErrInvalidCompose, k, err)
					}
				default:
					return nil, fmt.Errorf("%w: forbidden option %q on %q", ErrInvalidCompose, sk, k)
				}
			}
		}
		out[k] = true
	}
	return out, nil
}

func validateComposeService(name string, m map[string]any, spec ComposeStackSpec, clientRoot, repoRoot string, declaredVols map[string]bool, allowedPorts map[int]bool) (ComposeServiceSpec, error) {
	for k := range m {
		if !allowedServiceKeys[k] {
			return ComposeServiceSpec{}, fmt.Errorf("%w: service %q disallowed key %q", ErrInvalidCompose, name, k)
		}
	}
	if b, ok := m["privileged"].(bool); (m["privileged"] != nil && !ok) || b {
		return ComposeServiceSpec{}, fmt.Errorf("%w: service %q: privileged is forbidden", ErrInvalidCompose, name)
	}
	for _, nk := range []string{"network_mode", "pid", "ipc", "uts", "userns_mode", "userns"} {
		if v := m[nk]; v != nil {
			if s, ok := v.(string); !ok || strings.TrimSpace(s) != "" {
				return ComposeServiceSpec{}, fmt.Errorf("%w: service %q: %s is forbidden", ErrInvalidCompose, name, nk)
			}
		}
	}
	if sec := m["security_opt"]; sec != nil {
		items, err := asStringList(sec)
		if err != nil {
			return ComposeServiceSpec{}, fmt.Errorf("%w: service %q security_opt: %w", ErrInvalidCompose, name, err)
		}
		for _, it := range items {
			if it != "no-new-privileges:true" && it != "no-new-privileges" {
				return ComposeServiceSpec{}, fmt.Errorf("%w: service %q security_opt %q is forbidden", ErrInvalidCompose, name, it)
			}
		}
	}
	svc := ComposeServiceSpec{
		Name: name, MemoryMB: cmp.Or(spec.MemoryMB, DefaultServiceMemoryMB), PIDs: cmp.Or(spec.PIDs, defaultServicePIDs),
		CPUs: cmp.Or(spec.CPUs, defaultServiceCPUs), Env: map[string]string{}, Labels: map[string]string{},
	}
	if v := m["image"]; v != nil {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" || hasControlOrSpace(s) {
			return ComposeServiceSpec{}, fmt.Errorf("%w: service %q invalid image", ErrInvalidCompose, name)
		}
		svc.Image = strings.TrimSpace(s)
	}
	if b := m["build"]; b != nil {
		ctxDir, df, err := validateComposeBuild(b, repoRoot)
		if err != nil {
			return ComposeServiceSpec{}, fmt.Errorf("%w: service %q build: %w", ErrInvalidCompose, name, err)
		}
		svc.BuildContext, svc.Dockerfile = ctxDir, df
	}
	if svc.Image == "" && svc.BuildContext == "" {
		return ComposeServiceSpec{}, fmt.Errorf("%w: service %q needs image or build", ErrInvalidCompose, name)
	}
	if u := m["user"]; u != nil {
		if us, ok := u.(string); !ok || validateNonRootUser(us) != nil {
			return ComposeServiceSpec{}, fmt.Errorf("%w: service %q invalid user", ErrInvalidCompose, name)
		} else {
			svc.User = strings.TrimSpace(us)
		}
	}
	if wd := m["working_dir"]; wd != nil {
		if ws, ok := wd.(string); !ok || !path.IsAbs(ws) || strings.Contains(ws, "..") || hasControlOrSpace(ws) {
			return ComposeServiceSpec{}, fmt.Errorf("%w: service %q invalid working_dir", ErrInvalidCompose, name)
		} else {
			svc.WorkingDir = ws
		}
	}
	if ro, ok := m["read_only"].(bool); m["read_only"] != nil && !ok {
		return ComposeServiceSpec{}, fmt.Errorf("%w: service %q read_only must be bool", ErrInvalidCompose, name)
	} else {
		svc.ReadOnly = ro
	}
	var err error
	if svc.Command, err = parseOptionalCmd(m["command"]); err != nil {
		return ComposeServiceSpec{}, fmt.Errorf("%w: service %q command: %w", ErrInvalidCompose, name, err)
	}
	if svc.Entrypoint, err = parseOptionalCmd(m["entrypoint"]); err != nil {
		return ComposeServiceSpec{}, fmt.Errorf("%w: service %q entrypoint: %w", ErrInvalidCompose, name, err)
	}
	if svc.Env, err = parseComposeEnv(m["environment"]); err != nil {
		return ComposeServiceSpec{}, fmt.Errorf("%w: service %q env: %w", ErrInvalidCompose, name, err)
	}
	if svc.Mounts, err = parseComposeVolumes(spec.ClientID, spec.SessionID, clientRoot, repoRoot, declaredVols, m["volumes"]); err != nil {
		return ComposeServiceSpec{}, fmt.Errorf("%w: service %q volumes: %w", ErrInvalidCompose, name, err)
	}
	if svc.Ports, err = parseComposePorts(allowedPorts, m["ports"]); err != nil {
		return ComposeServiceSpec{}, fmt.Errorf("%w: service %q ports: %w", ErrInvalidCompose, name, err)
	}
	if svc.DependsOn, err = parseComposeDependsOn(m["depends_on"]); err != nil {
		return ComposeServiceSpec{}, fmt.Errorf("%w: service %q depends_on: %w", ErrInvalidCompose, name, err)
	}
	return svc, nil
}

func validateComposeBuild(raw any, repoRoot string) (string, string, error) {
	ctxRel, dfRel := ".", "Dockerfile"
	switch v := raw.(type) {
	case string:
		ctxRel = strings.TrimSpace(v)
		if ctxRel == "" {
			return "", "", errors.New("build context cannot be empty")
		}
	case map[string]any:
		for k := range v {
			if k != "context" && k != "dockerfile" {
				return "", "", fmt.Errorf("disallowed build key %q", k)
			}
		}
		if rawCtx, ok := v["context"]; ok && rawCtx != nil {
			c, ok := rawCtx.(string)
			if !ok || strings.TrimSpace(c) == "" {
				return "", "", errors.New("build.context must be non-empty string")
			}
			ctxRel = strings.TrimSpace(c)
		}
		if rawDF, ok := v["dockerfile"]; ok && rawDF != nil {
			d, ok := rawDF.(string)
			if !ok || strings.TrimSpace(d) == "" {
				return "", "", errors.New("build.dockerfile must be non-empty string")
			}
			dfRel = strings.TrimSpace(d)
		}
	default:
		return "", "", errors.New("build must be string or mapping")
	}
	ctxAbs, err := resolvePathWithinRoot(repoRoot, ctxRel, true)
	if err != nil {
		return "", "", fmt.Errorf("context escapes repo root: %w", err)
	}
	if !filepath.IsAbs(dfRel) {
		dfRel = filepath.Join(ctxAbs, dfRel)
	}
	dfAbs, err := resolvePathWithinRoot(repoRoot, dfRel, false)
	if err != nil {
		return "", "", fmt.Errorf("dockerfile escapes repo root: %w", err)
	}
	return ctxAbs, dfAbs, nil
}

func resolvePathWithinRoot(root, candidate string, mustExist bool) (string, error) {
	if strings.ContainsRune(candidate, 0) || strings.ContainsAny(candidate, "~$") {
		return "", errors.New("invalid path characters")
	}
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(root, candidate)
	}
	clean := filepath.Clean(candidate)
	if !isSubpath(root, clean) {
		return "", fmt.Errorf("%q outside %q", clean, root)
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		if !isSubpath(root, resolved) {
			return "", fmt.Errorf("symlink %q escapes %q", resolved, root)
		}
		return resolved, nil
	} else if mustExist || !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if _, lerr := os.Lstat(clean); lerr == nil {
		return "", fmt.Errorf("dangling symlink %q cannot be verified within %q", clean, root)
	} else if !errors.Is(lerr, os.ErrNotExist) {
		return "", lerr
	}
	resolvedParent, err := filepath.EvalSymlinks(filepath.Dir(clean))
	if err != nil || !isSubpath(root, resolvedParent) {
		return "", cmp.Or(err, fmt.Errorf("parent %q escapes %q", filepath.Dir(clean), root))
	}
	return filepath.Join(resolvedParent, filepath.Base(clean)), nil
}

func isSubpath(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func parseComposeVolumes(clientID, sessionID, clientRoot, repoRoot string, declaredVols map[string]bool, raw any) ([]ComposeMountSpec, error) {
	if raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, errors.New("volumes must be a list")
	}
	var out []ComposeMountSpec
	for _, it := range items {
		var volType, src, dst string
		var ro bool
		switch v := it.(type) {
		case string:
			parts := strings.Split(v, ":")
			if len(parts) < 2 || len(parts) > 3 {
				return nil, fmt.Errorf("invalid volume %q", v)
			}
			src, dst = strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			if len(parts) == 3 && parts[2] != "rw" {
				if parts[2] != "ro" {
					return nil, fmt.Errorf("invalid mode %q", parts[2])
				}
				ro = true
			}
		case map[string]any:
			for mk := range v {
				if mk != "type" && mk != "source" && mk != "target" && mk != "read_only" {
					return nil, fmt.Errorf("disallowed volume key %q", mk)
				}
			}
			if tRaw, ok := v["type"]; ok && tRaw != nil {
				ts, ok := tRaw.(string)
				if !ok || (ts != "" && ts != "bind" && ts != "volume") {
					return nil, fmt.Errorf("unsupported volume type %v", tRaw)
				}
				volType = ts
			}
			if sRaw, ok := v["source"]; ok && sRaw != nil {
				ss, ok := sRaw.(string)
				if !ok {
					return nil, errors.New("volume source must be string")
				}
				src = strings.TrimSpace(ss)
			}
			if tRaw, ok := v["target"]; ok && tRaw != nil {
				ts, ok := tRaw.(string)
				if !ok {
					return nil, errors.New("volume target must be string")
				}
				dst = strings.TrimSpace(ts)
			}
			if roRaw, ok := v["read_only"]; ok && roRaw != nil {
				b, ok := roRaw.(bool)
				if !ok {
					return nil, errors.New("volume read_only must be bool")
				}
				ro = b
			}
		default:
			return nil, errors.New("invalid volume entry")
		}
		if src == "" || dst == "" || !path.IsAbs(dst) || strings.Contains(dst, "..") || hasControlOrSpace(dst) {
			return nil, fmt.Errorf("invalid mount target %q", dst)
		}
		if l := strings.ToLower(filepath.ToSlash(src)); strings.Contains(l, "docker.sock") || strings.Contains(l, "podman.sock") || strings.Contains(l, "/run/podman") {
			return nil, fmt.Errorf("docker socket mount %q is forbidden", src)
		}
		if volType == "volume" {
			if strings.Contains(src, "/") || strings.HasPrefix(src, ".") || !declaredVols[src] {
				return nil, fmt.Errorf("undeclared compose volume %q", src)
			}
			out = append(out, ComposeMountSpec{Type: "volume", Source: "acf-cmp-" + clientID + "-" + sessionID + "-" + src, Target: dst, ReadOnly: ro})
			continue
		}
		if volType == "" && !strings.Contains(src, "/") && !strings.HasPrefix(src, ".") {
			if !declaredVols[src] {
				return nil, fmt.Errorf("undeclared compose volume %q", src)
			}
			out = append(out, ComposeMountSpec{Type: "volume", Source: "acf-cmp-" + clientID + "-" + sessionID + "-" + src, Target: dst, ReadOnly: ro})
			continue
		}
		if !filepath.IsAbs(src) {
			src = filepath.Join(repoRoot, src)
		}
		resolved, err := resolvePathWithinRoot(clientRoot, src, false)
		if err != nil {
			return nil, fmt.Errorf("host bind %q outside client root: %w", src, err)
		}
		out = append(out, ComposeMountSpec{Type: "bind", Source: resolved, Target: dst, ReadOnly: ro})
	}
	return out, nil
}

func parseComposePorts(allowed map[int]bool, raw any) ([]ComposePortSpec, error) {
	if raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, errors.New("ports must be a list")
	}
	var out []ComposePortSpec
	for _, it := range items {
		p := ComposePortSpec{Protocol: "tcp"}
		switch v := it.(type) {
		case string:
			base, proto, hasProto := strings.Cut(strings.TrimSpace(v), "/")
			if hasProto {
				p.Protocol = proto
			}
			parts := strings.Split(base, ":")
			var hostStr, contStr string
			switch len(parts) {
			case 1:
				contStr = parts[0]
			case 2:
				hostStr, contStr = parts[0], parts[1]
			case 3:
				p.HostIP, hostStr, contStr = parts[0], parts[1], parts[2]
			default:
				return nil, fmt.Errorf("invalid port %q", v)
			}
			var err error
			if p.ContainerPort, err = strconv.Atoi(contStr); err != nil {
				return nil, fmt.Errorf("invalid container port %q", contStr)
			}
			if len(parts) >= 2 {
				if p.HostPort, err = strconv.Atoi(hostStr); err != nil || p.HostPort < 1 || p.HostPort > 65535 {
					return nil, fmt.Errorf("invalid host port %q", hostStr)
				}
			}
		case map[string]any:
			for mk := range v {
				if mk != "target" && mk != "published" && mk != "host_ip" && mk != "protocol" {
					return nil, fmt.Errorf("disallowed port key %q", mk)
				}
			}
			var err error
			if p.ContainerPort, err = parsePortInt(v["target"]); err != nil {
				return nil, fmt.Errorf("invalid target port: %w", err)
			}
			if pubRaw, ok := v["published"]; ok && pubRaw != nil {
				if p.HostPort, err = parsePortInt(pubRaw); err != nil || p.HostPort < 1 || p.HostPort > 65535 {
					return nil, fmt.Errorf("invalid published port %v", pubRaw)
				}
			}
			if hipRaw, ok := v["host_ip"]; ok && hipRaw != nil {
				hip, ok := hipRaw.(string)
				if !ok {
					return nil, errors.New("host_ip must be string")
				}
				p.HostIP = strings.TrimSpace(hip)
			}
			if prRaw, ok := v["protocol"]; ok && prRaw != nil {
				pr, ok := prRaw.(string)
				if !ok {
					return nil, errors.New("protocol must be string")
				}
				p.Protocol = pr
			}
		default:
			return nil, errors.New("invalid port entry")
		}
		if p.ContainerPort < 1 || p.ContainerPort > 65535 || (p.Protocol != "tcp" && p.Protocol != "udp") {
			return nil, errors.New("invalid port mapping")
		}
		if p.HostIP != "" && (p.HostPort == 0 || (p.HostIP != "127.0.0.1" && p.HostIP != "::1")) {
			return nil, fmt.Errorf("host ip %q with port %d not allowed by client profile", p.HostIP, p.HostPort)
		}
		if p.HostPort > 0 {
			if !allowed[p.HostPort] {
				return nil, fmt.Errorf("host port %d (%s) not allowed by client profile", p.HostPort, p.HostIP)
			}
			p.HostIP = "127.0.0.1"
		}
		out = append(out, p)
	}
	return out, nil
}

func parseComposeDependsOn(raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	if arr, ok := raw.([]any); ok {
		return asStringList(arr)
	}
	if m, ok := raw.(map[string]any); ok {
		return slices.Sorted(maps.Keys(m)), nil
	}
	return nil, errors.New("depends_on must be list or mapping")
}

func topoSortComposeServices(byName map[string]ComposeServiceSpec) ([]ComposeServiceSpec, error) {
	state, out := make(map[string]int, len(byName)), make([]ComposeServiceSpec, 0, len(byName))
	var visit func(string) error
	visit = func(n string) error {
		if state[n] == 1 {
			return fmt.Errorf("%w: dependency cycle at %q", ErrInvalidCompose, n)
		}
		if state[n] == 2 {
			return nil
		}
		state[n] = 1
		svc := byName[n]
		for _, dep := range svc.DependsOn {
			if _, ok := byName[dep]; !ok {
				return fmt.Errorf("%w: unknown depends_on %q", ErrInvalidCompose, dep)
			}
			if err := visit(dep); err != nil {
				return err
			}
		}
		state[n] = 2
		out = append(out, svc)
		return nil
	}
	for _, n := range slices.Sorted(maps.Keys(byName)) {
		if err := visit(n); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func parseComposeEnv(raw any) (map[string]string, error) {
	out := map[string]string{}
	if raw == nil {
		return out, nil
	}
	switch v := raw.(type) {
	case map[string]any:
		for k, val := range v {
			s := ""
			if val != nil {
				s = fmt.Sprint(val)
			}
			if !envKeyRe.MatchString(k) || strings.ContainsAny(s, "\x00\r\n") {
				return nil, fmt.Errorf("invalid env %q", k)
			}
			out[k] = s
		}
	case []any:
		items, err := asStringList(v)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			k, val, ok := strings.Cut(item, "=")
			if !ok || !envKeyRe.MatchString(k) || strings.ContainsAny(val, "\x00\r\n") {
				return nil, fmt.Errorf("invalid env %q", item)
			}
			out[k] = val
		}
	default:
		return nil, errors.New("environment must be mapping or list")
	}
	return out, nil
}

func parseOptionalCmd(raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	if s, ok := raw.(string); ok {
		return strings.Fields(s), nil
	}
	return asStringList(raw)
}

func asStringList(raw any) ([]string, error) {
	arr, ok := raw.([]any)
	if !ok {
		return nil, errors.New("expected list")
	}
	out := make([]string, 0, len(arr))
	for _, it := range arr {
		if s, ok := it.(string); !ok || strings.ContainsRune(s, 0) {
			return nil, errors.New("expected string item")
		} else {
			out = append(out, s)
		}
	}
	return out, nil
}

// StartComposeStack validates the compose stack, ensures the session private internal network,
// builds any local images, and starts all sanitized services. Fails closed and cleans up on error.
func (c *EngineClient) StartComposeStack(ctx context.Context, spec ComposeStackSpec) (ComposeStackInfo, error) {
	if err := c.checkReady(); err != nil {
		return ComposeStackInfo{}, err
	}
	stack, err := LoadAndValidateComposeStack(spec)
	if err != nil {
		return ComposeStackInfo{}, err
	}
	netName := sessionServiceNetworkName(spec.ClientID, spec.SessionID)
	if err := c.ensureSessionPrivateNetwork(ctx, netName, spec.ClientID, spec.SessionID); err != nil {
		return ComposeStackInfo{}, fmt.Errorf("%w: %w", ErrComposeFailed, err)
	}
	for _, vol := range stack.NamedVolumes {
		if err := c.ensureVolume(ctx, vol, map[string]string{LabelManaged: "true", LabelClient: spec.ClientID, LabelKind: KindCompose, LabelSession: spec.SessionID}, true); err != nil {
			_ = c.StopComposeStack(context.Background(), spec.ClientID, spec.SessionID)
			return ComposeStackInfo{}, fmt.Errorf("%w: %w", ErrComposeFailed, err)
		}
	}
	info := ComposeStackInfo{ClientID: spec.ClientID, SessionID: spec.SessionID, NetworkName: netName}
	for _, svc := range stack.Services {
		si, err := c.startComposeService(ctx, spec, svc, netName)
		if err != nil {
			_ = c.StopComposeStack(context.Background(), spec.ClientID, spec.SessionID)
			return ComposeStackInfo{}, err
		}
		info.Services = append(info.Services, si)
	}
	return info, nil
}

func (c *EngineClient) startComposeService(ctx context.Context, spec ComposeStackSpec, svc ComposeServiceSpec, netName string) (ComposeServiceInfo, error) {
	img := svc.Image
	if svc.BuildContext != "" {
		img = fmt.Sprintf("acf-compose-%s-%s-%s:local", spec.ClientID, spec.SessionID, svc.Name)
		if spec.Exec != nil {
			var env []string
			if c.info.SocketPath != "" {
				dockerHost := c.info.SocketPath
				if !strings.Contains(dockerHost, "://") {
					dockerHost = "unix://" + dockerHost
				}
				env = append(os.Environ(), "DOCKER_HOST="+dockerHost)
			}
			if out, err := spec.Exec(ctx, svc.BuildContext, env, "docker", "build", "-f", svc.Dockerfile, "-t", img, svc.BuildContext); err != nil {
				return ComposeServiceInfo{}, fmt.Errorf("%w: build %q: %v (%s)", ErrComposeFailed, svc.Name, err, strings.TrimSpace(string(out)))
			}
		} else {
			relDF, err := filepath.Rel(svc.BuildContext, svc.Dockerfile)
			if err != nil || strings.HasPrefix(relDF, "..") {
				return ComposeServiceInfo{}, fmt.Errorf("%w: build %q: dockerfile must reside inside build context", ErrComposeFailed, svc.Name)
			}
			if out, err := BuildImageAPI(ctx, c.http, svc.BuildContext, relDF, img, "", nil); err != nil {
				return ComposeServiceInfo{}, fmt.Errorf("%w: build %q: %v (%s)", ErrComposeFailed, svc.Name, err, strings.TrimSpace(out))
			}
		}
	}
	mounts := make([]mountSpec, 0, len(svc.Mounts))
	for _, m := range svc.Mounts {
		mounts = append(mounts, mountSpec{Type: m.Type, Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
	}
	portBindings, exposed := map[string]any{}, map[string]any{}
	for _, p := range svc.Ports {
		key := fmt.Sprintf("%d/%s", p.ContainerPort, p.Protocol)
		exposed[key] = struct{}{}
		if p.HostPort > 0 {
			portBindings[key] = []map[string]string{{"HostIp": p.HostIP, "HostPort": strconv.Itoa(p.HostPort)}}
		}
	}
	envSlice := make([]string, 0, len(svc.Env))
	for _, k := range slices.Sorted(maps.Keys(svc.Env)) {
		envSlice = append(envSlice, k+"="+svc.Env[k])
	}
	memBytes, nanoCPUs, pids := int64(svc.MemoryMB)*1024*1024, int64(math.Round(svc.CPUs*1e9)), int64(svc.PIDs)
	labels := map[string]string{LabelManaged: "true", LabelKind: KindCompose, LabelClient: spec.ClientID, LabelSession: spec.SessionID, LabelService: svc.Name}
	createReq := map[string]any{
		"Image": img, "Env": envSlice, "Labels": labels, "ExposedPorts": exposed,
		"HostConfig": map[string]any{
			"Privileged": false, "CapDrop": []string{"ALL"}, "SecurityOpt": []string{"no-new-privileges:true"},
			"Memory": memBytes, "MemorySwap": memBytes, "NanoCpus": nanoCPUs, "PidsLimit": &pids,
			"ReadonlyRootfs": svc.ReadOnly, "NetworkMode": netName, "PidMode": "", "IpcMode": "", "UTSMode": "", "UsernsMode": "",
			"AutoRemove": false, "Mounts": mounts, "PortBindings": portBindings,
		},
		"NetworkingConfig": map[string]any{"EndpointsConfig": map[string]any{netName: map[string]any{"Aliases": []string{svc.Name}}}},
	}
	createReq["User"] = cmp.Or(svc.User, defaultComposeUser)
	if svc.WorkingDir != "" {
		createReq["WorkingDir"] = svc.WorkingDir
	}
	if len(svc.Command) > 0 {
		createReq["Cmd"] = svc.Command
	}
	if len(svc.Entrypoint) > 0 {
		createReq["Entrypoint"] = svc.Entrypoint
	}
	var created idResp
	cname := "acf-cmp-" + spec.ClientID + "-" + spec.SessionID + "-" + svc.Name
	createPath := "/containers/create?name=" + url.QueryEscape(cname)
	code, created, detail, err := c.createComposeContainer(ctx, createPath, createReq)
	if err == nil && code == http.StatusNotFound && svc.BuildContext == "" {
		if pullErr := c.pullImage(ctx, img); pullErr != nil {
			return ComposeServiceInfo{}, fmt.Errorf("%w: pull %q (%s): %v", ErrComposeFailed, svc.Name, img, pullErr)
		}
		code, created, detail, err = c.createComposeContainer(ctx, createPath, createReq)
	}
	if err != nil || (code != http.StatusCreated && code != http.StatusOK) || created.ID == "" {
		reason := detail
		if err != nil {
			reason = err.Error()
		} else if reason == "" {
			reason = "empty container id"
		}
		return ComposeServiceInfo{}, fmt.Errorf("%w: create %q (HTTP %d): %s", ErrComposeFailed, svc.Name, code, reason)
	}
	if err := c.startContainer(ctx, created.ID); err != nil {
		_ = c.deleteResource(context.Background(), fmt.Sprintf("/containers/%s?force=true&v=true", url.PathEscape(created.ID)), "container", created.ID)
		return ComposeServiceInfo{}, fmt.Errorf("%w: start %q: %w", ErrComposeFailed, svc.Name, err)
	}
	cur, found, err := c.inspectContainer(ctx, created.ID)
	if err != nil || !found {
		return ComposeServiceInfo{}, fmt.Errorf("%w: inspect %q: %v", ErrComposeFailed, svc.Name, err)
	}
	return ComposeServiceInfo{
		ID: cur.ID, Name: strings.TrimPrefix(cur.Name, "/"), ServiceName: svc.Name, ClientID: spec.ClientID, SessionID: spec.SessionID,
		NetworkName: netName, IPAddress: cur.NetworkSettings.Networks[netName].IPAddress, Running: cur.State.Running, Status: cur.State.Status, Labels: maps.Clone(cur.Config.Labels),
	}, nil
}

func (c *EngineClient) createComposeContainer(ctx context.Context, createPath string, createReq map[string]any) (int, idResp, string, error) {
	b, err := json.Marshal(createReq)
	if err != nil {
		return 0, idResp{}, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker"+createPath, bytes.NewReader(b))
	if err != nil {
		return 0, idResp{}, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, idResp{}, "", fmt.Errorf("%w: POST %s: %w", ErrEngineUnavailable, createPath, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, idResp{}, "", err
	}
	var msg struct{ Message string }
	_ = json.Unmarshal(raw, &msg)
	detail := cmp.Or(strings.TrimSpace(msg.Message), strings.TrimSpace(string(raw)))
	var created idResp
	if resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusOK {
		if len(bytes.TrimSpace(raw)) > 0 {
			if err := json.Unmarshal(raw, &created); err != nil {
				return resp.StatusCode, idResp{}, detail, fmt.Errorf("decode POST %s: %w", createPath, err)
			}
		}
	}
	return resp.StatusCode, created, detail, nil
}

func (c *EngineClient) pullImage(ctx context.Context, image string) error {
	image = strings.TrimSpace(image)
	if image == "" {
		return errors.New("empty image reference")
	}
	q := url.Values{}
	if strings.Contains(image, "@") {
		q.Set("fromImage", image)
	} else {
		lastSlash := strings.LastIndex(image, "/")
		if colon := strings.LastIndex(image, ":"); colon > lastSlash {
			q.Set("fromImage", image[:colon])
			q.Set("tag", image[colon+1:])
		} else {
			q.Set("fromImage", image)
			q.Set("tag", "latest")
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker/images/create?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	pullHTTP := &http.Client{Transport: c.http.Transport}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		pullHTTP.Timeout = 5 * time.Minute
	}
	resp, err := pullHTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%w: POST /images/create: %w", ErrEngineUnavailable, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var msg struct{ Message string }
		_ = json.Unmarshal(raw, &msg)
		detail := cmp.Or(strings.TrimSpace(msg.Message), strings.TrimSpace(string(raw)))
		return fmt.Errorf("docker API POST /images/create: HTTP %d (%s)", resp.StatusCode, detail)
	}
	dec := json.NewDecoder(resp.Body)
	for {
		var frame struct {
			Error       string
			ErrorDetail struct {
				Message string
			}
		}
		if err := dec.Decode(&frame); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return fmt.Errorf("read image pull stream: %w", err)
		}
		if msg := cmp.Or(strings.TrimSpace(frame.ErrorDetail.Message), strings.TrimSpace(frame.Error)); msg != "" {
			return errors.New(msg)
		}
	}
	return nil
}

// StopComposeStack stops and removes all managed compose containers and the session private network.
func (c *EngineClient) StopComposeStack(ctx context.Context, clientID, sessionID string) error {
	if err := c.checkReady(); err != nil {
		return err
	}
	if !clientIDRe.MatchString(clientID) || !clientIDRe.MatchString(sessionID) {
		return fmt.Errorf("%w: invalid client or session id", ErrInvalidResourceSpec)
	}
	filterJSON, _ := json.Marshal(map[string][]string{"label": {LabelManaged + "=true", LabelKind + "=" + KindCompose, LabelClient + "=" + clientID, LabelSession + "=" + sessionID}})
	var listed []idResp
	if code, err := c.doJSON(ctx, http.MethodGet, "/containers/json?all=true&filters="+url.QueryEscape(string(filterJSON)), nil, &listed); err != nil || code != http.StatusOK {
		return cmp.Or(err, fmt.Errorf("list compose containers: HTTP %d", code))
	}
	var errs []error
	for _, item := range listed {
		if item.ID == "" {
			continue
		}
		cur, found, err := c.inspectContainer(ctx, item.ID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !found || cur.Config.Labels[LabelManaged] != "true" || cur.Config.Labels[LabelKind] != KindCompose ||
			cur.Config.Labels[LabelClient] != clientID || cur.Config.Labels[LabelSession] != sessionID {
			continue
		}
		if cur.State.Running {
			if err := c.stopContainer(ctx, cur.ID); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if err := c.deleteResource(ctx, fmt.Sprintf("/containers/%s?force=true&v=true", url.PathEscape(cur.ID)), "container", cur.ID); err != nil {
			errs = append(errs, err)
		}
	}
	errs = append(errs, c.removeSessionPrivateNetworks(ctx, clientID, sessionID))
	volFilter, _ := json.Marshal(map[string][]string{"label": {LabelManaged + "=true", LabelKind + "=" + KindCompose, LabelClient + "=" + clientID, LabelSession + "=" + sessionID}})
	var volResp struct{ Volumes []volumeObj }
	if code, err := c.doJSON(ctx, http.MethodGet, "/volumes?filters="+url.QueryEscape(string(volFilter)), nil, &volResp); err != nil {
		errs = append(errs, err)
	} else if code != http.StatusOK {
		errs = append(errs, fmt.Errorf("list compose volumes: HTTP %d", code))
	} else {
		for _, v := range volResp.Volumes {
			if v.Name != "" && v.Labels[LabelManaged] == "true" && v.Labels[LabelKind] == KindCompose &&
				v.Labels[LabelClient] == clientID && v.Labels[LabelSession] == sessionID {
				if err := c.deleteResource(ctx, "/volumes/"+url.PathEscape(v.Name), "volume", v.Name); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	return errors.Join(errs...)
}

// RestartComposeService restarts a single session-scoped compose service container.
func (c *EngineClient) RestartComposeService(ctx context.Context, clientID, sessionID, service string) (ComposeServiceInfo, error) {
	if err := c.checkReady(); err != nil {
		return ComposeServiceInfo{}, err
	}
	if !clientIDRe.MatchString(clientID) || !clientIDRe.MatchString(sessionID) || !composeServiceNameRe.MatchString(service) {
		return ComposeServiceInfo{}, fmt.Errorf("%w: invalid client, session, or service", ErrInvalidResourceSpec)
	}
	filterJSON, _ := json.Marshal(map[string][]string{"label": {LabelManaged + "=true", LabelKind + "=" + KindCompose, LabelClient + "=" + clientID, LabelSession + "=" + sessionID, LabelService + "=" + service}})
	var listed []idResp
	if code, err := c.doJSON(ctx, http.MethodGet, "/containers/json?all=true&filters="+url.QueryEscape(string(filterJSON)), nil, &listed); err != nil || code != http.StatusOK || len(listed) == 0 {
		return ComposeServiceInfo{}, fmt.Errorf("%w: service %q not found in session %q", ErrComposeFailed, service, sessionID)
	}
	cid := listed[0].ID
	cur, found, err := c.inspectContainer(ctx, cid)
	if err != nil || !found {
		return ComposeServiceInfo{}, fmt.Errorf("%w: inspect %q: %v", ErrComposeFailed, cid, err)
	}
	if !hasComposeServiceLabels(cur.Config.Labels, clientID, sessionID, service) {
		return ComposeServiceInfo{}, fmt.Errorf("%w: container %q labels do not match session/service", ErrComposeFailed, cid)
	}
	if code, err := c.doJSON(ctx, http.MethodPost, "/containers/"+url.PathEscape(cid)+"/restart", nil, nil); err != nil || (code != http.StatusNoContent && code != http.StatusOK) {
		return ComposeServiceInfo{}, fmt.Errorf("%w: restart %q (HTTP %d): %v", ErrComposeFailed, service, code, err)
	}
	cur, _, err = c.inspectContainer(ctx, cid)
	if err != nil {
		return ComposeServiceInfo{}, err
	}
	netName := sessionServiceNetworkName(clientID, sessionID)
	return ComposeServiceInfo{
		ID: cur.ID, Name: strings.TrimPrefix(cur.Name, "/"), ServiceName: service, ClientID: clientID, SessionID: sessionID,
		NetworkName: netName, IPAddress: cur.NetworkSettings.Networks[netName].IPAddress, Running: cur.State.Running, Status: cur.State.Status,
		Labels: maps.Clone(cur.Config.Labels),
	}, nil
}

// RebuildComposeService re-validates, rebuilds, and replaces a single session-scoped compose service.
func (c *EngineClient) RebuildComposeService(ctx context.Context, spec ComposeStackSpec, service string) (ComposeServiceInfo, error) {
	if err := c.checkReady(); err != nil {
		return ComposeServiceInfo{}, err
	}
	stack, err := LoadAndValidateComposeStack(spec)
	if err != nil {
		return ComposeServiceInfo{}, err
	}
	for i := range stack.Services {
		if stack.Services[i].Name == service {
			netName := sessionServiceNetworkName(spec.ClientID, spec.SessionID)
			if err := c.ensureSessionPrivateNetwork(ctx, netName, spec.ClientID, spec.SessionID); err != nil {
				return ComposeServiceInfo{}, err
			}
			for _, vol := range stack.NamedVolumes {
				if err := c.ensureVolume(ctx, vol, map[string]string{LabelManaged: "true", LabelClient: spec.ClientID, LabelKind: KindCompose, LabelSession: spec.SessionID}, true); err != nil {
					return ComposeServiceInfo{}, fmt.Errorf("%w: %w", ErrComposeFailed, err)
				}
			}
			cname := "acf-cmp-" + spec.ClientID + "-" + spec.SessionID + "-" + service
			cur, found, err := c.inspectContainer(ctx, cname)
			if err != nil {
				return ComposeServiceInfo{}, fmt.Errorf("%w: inspect %q: %w", ErrComposeFailed, cname, err)
			}
			if found {
				if !hasComposeServiceLabels(cur.Config.Labels, spec.ClientID, spec.SessionID, service) {
					return ComposeServiceInfo{}, fmt.Errorf("%w: container %q labels do not match session/service", ErrComposeFailed, cname)
				}
				if cur.State.Running {
					if err := c.stopContainer(ctx, cur.ID); err != nil {
						return ComposeServiceInfo{}, fmt.Errorf("%w: stop %q: %w", ErrComposeFailed, cname, err)
					}
				}
				if err := c.deleteResource(ctx, fmt.Sprintf("/containers/%s?force=true&v=true", url.PathEscape(cur.ID)), "container", cur.ID); err != nil {
					return ComposeServiceInfo{}, fmt.Errorf("%w: remove %q: %w", ErrComposeFailed, cname, err)
				}
			}
			return c.startComposeService(ctx, spec, stack.Services[i], netName)
		}
	}
	return ComposeServiceInfo{}, fmt.Errorf("%w: service %q not in compose stack", ErrComposeFailed, service)
}

func hasComposeServiceLabels(labels map[string]string, clientID, sessionID, service string) bool {
	return labels[LabelManaged] == "true" &&
		labels[LabelKind] == KindCompose &&
		labels[LabelClient] == clientID &&
		labels[LabelSession] == sessionID &&
		labels[LabelService] == service
}

func validateComposeLabels(raw any) error {
	if raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case map[string]any:
		for k, val := range v {
			if strings.TrimSpace(k) == "" || strings.ContainsAny(k, "\x00\r\n") {
				return fmt.Errorf("invalid label key %q", k)
			}
			if val != nil {
				s, ok := val.(string)
				if !ok || strings.ContainsAny(s, "\x00\r\n") {
					return fmt.Errorf("label %q must be string", k)
				}
			}
		}
		return nil
	case []any:
		items, err := asStringList(v)
		if err != nil {
			return err
		}
		for _, item := range items {
			k, val, ok := strings.Cut(item, "=")
			if !ok || strings.TrimSpace(k) == "" || strings.ContainsAny(k+val, "\x00\r\n") {
				return fmt.Errorf("invalid label %q", item)
			}
		}
		return nil
	default:
		return errors.New("labels must be mapping or list")
	}
}

func parsePortInt(raw any) (int, error) {
	switch v := raw.(type) {
	case int:
		return v, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v != math.Trunc(v) || v < 1 || v > 65535 {
			return 0, fmt.Errorf("invalid port %v", v)
		}
		return int(v), nil
	case string:
		if v != strings.TrimSpace(v) {
			return 0, fmt.Errorf("invalid port %q", v)
		}
		return strconv.Atoi(v)
	default:
		return 0, fmt.Errorf("invalid port type %T", raw)
	}
}
