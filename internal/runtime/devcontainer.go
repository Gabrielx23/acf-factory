package runtime

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

var (
	ErrDevcontainerConfig = errors.New("invalid devcontainer configuration")
	ErrDevcontainerBuild  = errors.New("devcontainer image build failed")
	posixUsernameRe       = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
)

// SanitizedDevcontainer holds normalized host-safe devcontainer.json and any stripped settings.
type SanitizedDevcontainer struct {
	Raw                                         map[string]any
	NormalizedJSON                              []byte
	IgnoredSettings                             []string
	PostCreateCommand                           []string
	Image, Dockerfile, BuildContext, RemoteUser string
	HasFeatures                                 bool
}

// DevcontainerBuildSpec configures building and caching a devcontainer + T-03 factory layer image.
type DevcontainerBuildSpec struct {
	RepoDir, ConfigPath, FactoryRoot, Arch, HarnessVersion, SocketPath, DevcontainerCLI string
	Rebuild                                                                             bool
	Exec                                                                                func(context.Context, string, []string, string, ...string) ([]byte, error)
	ImageExists                                                                         func(ctx context.Context, tag string) (bool, error)
}

// DevcontainerBuildResult describes the built or cached session image and any ignored host-reaching settings.
type DevcontainerBuildResult struct {
	ImageTag          string   `json:"image_tag"`
	CacheKey          string   `json:"cache_key"`
	Cached            bool     `json:"cached"`
	IgnoredSettings   []string `json:"ignored_settings,omitempty"`
	PostCreateCommand []string `json:"post_create_command,omitempty"`
	BuildLog          string   `json:"build_log,omitempty"`
}

type dcField struct {
	m map[string]any
	k string
	s *string
}

// ParseAndSanitizeDevcontainer parses JSONC devcontainer.json, strips host-reaching settings (S-21), and normalizes JSON.
func ParseAndSanitizeDevcontainer(raw []byte) (SanitizedDevcontainer, error) {
	stripped, err := stripJSONC(raw)
	if err != nil {
		return SanitizedDevcontainer{}, fmt.Errorf("%w: %w", ErrDevcontainerConfig, err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(stripped, &cfg); err != nil || cfg == nil {
		return SanitizedDevcontainer{}, fmt.Errorf("%w: %v", ErrDevcontainerConfig, cmp.Or(err, errors.New("empty devcontainer.json")))
	}
	var ignored []string
	for _, key := range []string{"privileged", "initializeCommand", "capAdd", "networkMode", "mounts", "runArgs", "dockerComposeFile", "securityOpt", "workspaceMount"} {
		if v, ok := cfg[key]; ok {
			delete(cfg, key)
			if key == "initializeCommand" || !isEmptyValue(v) {
				ignored = append(append(ignored, key), inspectHostFlags(v, key == "runArgs")...)
			}
		}
	}
	out := SanitizedDevcontainer{Image: stringField(cfg, "image"), RemoteUser: cmp.Or(stringField(cfg, "remoteUser"), stringField(cfg, "containerUser"))}
	bMap, hasBuildMap := cfg["build"].(map[string]any)
	if cfg["build"] != nil && !hasBuildMap {
		return SanitizedDevcontainer{}, fmt.Errorf("%w: build must be an object", ErrDevcontainerConfig)
	}
	if opts, ok := bMap["options"]; ok && !isEmptyValue(opts) {
		ignored = append(append(ignored, "build.options"), inspectHostFlags(opts, true)...)
	}
	delete(bMap, "options")
	var bDF, bCtx, topDF, topCtx string
	for _, it := range []dcField{{bMap, "dockerfile", &bDF}, {bMap, "context", &bCtx}, {cfg, "dockerFile", &topDF}, {cfg, "context", &topCtx}} {
		if v, ok := it.m[it.k]; ok && v != nil {
			s, ok := v.(string)
			if !ok {
				return SanitizedDevcontainer{}, fmt.Errorf("%w: %s must be a string", ErrDevcontainerConfig, it.k)
			}
			*it.s = strings.TrimSpace(s)
		}
	}
	out.Dockerfile, out.BuildContext = cmp.Or(bDF, topDF), cmp.Or(bCtx, topCtx)
	if featMap, ok := cfg["features"].(map[string]any); ok {
		for k := range featMap {
			if lk := strings.ToLower(k); strings.Contains(lk, "docker-in-docker") || strings.Contains(lk, "docker-outside-of-docker") {
				delete(featMap, k)
				ignored = append(ignored, "features:"+k)
			}
		}
		if out.HasFeatures = len(featMap) > 0; !out.HasFeatures {
			delete(cfg, "features")
		}
	}
	if rawPC, ok := cfg["postCreateCommand"]; ok && !isEmptyValue(rawPC) {
		pc, err := parsePostCreateCommand(rawPC)
		if err != nil {
			return SanitizedDevcontainer{}, fmt.Errorf("%w: invalid postCreateCommand: %w", ErrDevcontainerConfig, err)
		}
		out.PostCreateCommand = pc
	}
	slices.Sort(ignored)
	out.IgnoredSettings = slices.Compact(ignored)
	out.Raw, out.NormalizedJSON = cfg, nil
	out.NormalizedJSON, _ = json.Marshal(cfg)
	if out.RemoteUser != "" && !strings.EqualFold(out.RemoteUser, "root") && out.RemoteUser != "0" && !posixUsernameRe.MatchString(out.RemoteUser) {
		return SanitizedDevcontainer{}, fmt.Errorf("%w: invalid remoteUser %q", ErrDevcontainerConfig, out.RemoteUser)
	}
	if out.Image == "" && out.Dockerfile == "" {
		return SanitizedDevcontainer{}, fmt.Errorf("%w: must specify either \"image\" or \"build.dockerfile\"", ErrDevcontainerConfig)
	}
	return out, nil
}

func parsePostCreateCommand(raw any) ([]string, error) {
	switch v := raw.(type) {
	case string:
		s := strings.TrimSpace(v)
		if s == "" || strings.ContainsRune(s, 0) {
			return nil, errors.New("empty or invalid command string")
		}
		return []string{"sh", "-lc", s}, nil
	case []any:
		return asStringList(v)
	case map[string]any:
		var parts []string
		for _, k := range slices.Sorted(maps.Keys(v)) {
			switch item := v[k].(type) {
			case string:
				if strings.TrimSpace(item) == "" || strings.ContainsRune(item, 0) {
					return nil, fmt.Errorf("command %q is invalid", k)
				}
				parts = append(parts, item)
			case []any:
				list, err := asStringList(item)
				if err != nil {
					return nil, fmt.Errorf("command %q: %w", k, err)
				}
				parts = append(parts, strings.Join(list, " "))
			default:
				return nil, fmt.Errorf("command %q must be string or string array", k)
			}
		}
		if len(parts) == 0 {
			return nil, nil
		}
		return []string{"sh", "-lc", strings.Join(parts, " && ")}, nil
	default:
		return nil, errors.New("must be string, array, or object")
	}
}

// DevcontainerCacheKey returns sha256(normalizedConfig + harnessVersion + arch) as hex.
func DevcontainerCacheKey(normalizedConfig []byte, harnessVersion, arch string) string {
	h := sha256.New()
	h.Write(normalizedConfig)
	fmt.Fprintf(h, "\n%s\n%s", cmp.Or(harnessVersion, ClaudeVersion+"+"+AgyBuildID), arch)
	return hex.EncodeToString(h.Sum(nil))
}

// BuildDevcontainerImage parses devcontainer.json, checks the cache, builds the base image, and applies the T-03 factory layer.
func BuildDevcontainerImage(ctx context.Context, spec DevcontainerBuildSpec) (DevcontainerBuildResult, error) {
	arch := cmp.Or(spec.Arch, runtime.GOARCH)
	if arch != "arm64" && arch != "amd64" {
		return DevcontainerBuildResult{}, fmt.Errorf("%w: arch %q (supported: arm64, amd64)", ErrUnsupportedPlatform, arch)
	}
	repoRoot, cfgPath, err := resolveDevcontainerPaths(spec.RepoDir, spec.ConfigPath)
	if err != nil {
		return DevcontainerBuildResult{}, err
	}
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		return DevcontainerBuildResult{}, fmt.Errorf("%w: read %s: %w", ErrDevcontainerConfig, cfgPath, err)
	}
	sanitized, err := ParseAndSanitizeDevcontainer(rawCfg)
	if err != nil {
		return DevcontainerBuildResult{}, err
	}
	cacheInput := sanitized.NormalizedJSON
	dfPath, ctxPath, tmpCfgJSON, err := confineAndResolveConfig(repoRoot, filepath.Dir(cfgPath), sanitized)
	if err != nil {
		return DevcontainerBuildResult{}, err
	}
	if dfPath != "" {
		dfBytes, err := os.ReadFile(dfPath)
		if err != nil {
			return DevcontainerBuildResult{}, fmt.Errorf("%w: read dockerfile %s: %w", ErrDevcontainerConfig, dfPath, err)
		}
		cacheInput = append(append([]byte{}, sanitized.NormalizedJSON...), dfBytes...)
	}
	cacheKey := DevcontainerCacheKey(cacheInput, spec.HarnessVersion, arch)
	finalTag := fmt.Sprintf("acf-session:%s-%s", arch, cacheKey[:24])
	if !spec.Rebuild {
		if ok, err := checkImageExists(ctx, spec, finalTag); err == nil && ok {
			return DevcontainerBuildResult{ImageTag: finalTag, CacheKey: cacheKey, Cached: true, IgnoredSettings: sanitized.IgnoredSettings, PostCreateCommand: sanitized.PostCreateCommand}, nil
		}
	}
	hasCustomExec := spec.Exec != nil
	if spec.Exec == nil {
		spec.Exec = func(ctx context.Context, dir string, env []string, name string, args ...string) ([]byte, error) {
			c := exec.CommandContext(ctx, name, args...)
			c.Dir, c.Env = dir, env
			return c.CombinedOutput()
		}
	}
	var env []string
	if spec.SocketPath != "" {
		dockerHost := spec.SocketPath
		if !strings.Contains(dockerHost, "://") {
			dockerHost = "unix://" + dockerHost
		}
		env = append(os.Environ(), "DOCKER_HOST="+dockerHost)
	}
	res, cli := DevcontainerBuildResult{CacheKey: cacheKey, IgnoredSettings: sanitized.IgnoredSettings, PostCreateCommand: sanitized.PostCreateCommand}, resolveDevcontainerCLI(spec.DevcontainerCLI)
	run := func(dir, msg, name string, args ...string) error {
		out, err := spec.Exec(ctx, dir, env, name, args...)
		if res.BuildLog += string(out); err != nil {
			return fmt.Errorf("%w: %s: %w", ErrDevcontainerBuild, msg, err)
		}
		return nil
	}
	var apiClient *http.Client
	getAPIClient := func() (*http.Client, error) {
		if apiClient != nil {
			return apiClient, nil
		}
		sock := spec.SocketPath
		if sock == "" {
			info, err := DiscoverEngine(ctx, DiscoverOptions{})
			if err != nil {
				return nil, err
			}
			sock = info.SocketPath
		}
		hc, err := newSocketHTTPClient(sock, 10*time.Minute)
		if err != nil {
			return nil, err
		}
		apiClient = hc
		return apiClient, nil
	}
	baseImage, baseTag := sanitized.Image, fmt.Sprintf("acf-dc-base:%s-%s", arch, cacheKey[:24])
	if cli != "" {
		tmpCfg, err := os.CreateTemp("", "acf-dc-*.json")
		if err != nil {
			return res, fmt.Errorf("%w: create temp config: %w", ErrDevcontainerBuild, err)
		}
		defer os.Remove(tmpCfg.Name())
		if _, wErr := tmpCfg.Write(tmpCfgJSON); cmp.Or(wErr, tmpCfg.Close()) != nil {
			return res, fmt.Errorf("%w: write sanitized config: %w", ErrDevcontainerBuild, cmp.Or(wErr, errors.New("close failed")))
		}
		if err := run(repoRoot, "devcontainer build", cli, "build", "--workspace-folder", repoRoot, "--config", tmpCfg.Name(), "--image-name", baseTag); err != nil {
			return res, err
		}
		baseImage = baseTag
	} else if sanitized.HasFeatures {
		return res, fmt.Errorf("%w: devcontainer CLI not found and devcontainer.json declares features", ErrDevcontainerBuild)
	} else if sanitized.Dockerfile != "" {
		if hasCustomExec {
			if err := run(ctxPath, "base docker build", "docker", "build", "--platform", "linux/"+arch, "-f", dfPath, "-t", baseTag, ctxPath); err != nil {
				return res, err
			}
		} else {
			hc, err := getAPIClient()
			if err != nil {
				return res, fmt.Errorf("%w: base docker build: %w", ErrDevcontainerBuild, err)
			}
			relDF, err := filepath.Rel(ctxPath, dfPath)
			if err != nil || strings.HasPrefix(relDF, "..") {
				return res, fmt.Errorf("%w: dockerfile must reside inside build context", ErrDevcontainerBuild)
			}
			buildLog, err := BuildImageAPI(ctx, hc, ctxPath, relDF, baseTag, "linux/"+arch, nil)
			if res.BuildLog += buildLog; err != nil {
				return res, fmt.Errorf("%w: base docker build: %w", ErrDevcontainerBuild, err)
			}
		}
		baseImage = baseTag
	}
	root := cmp.Or(spec.FactoryRoot, ".")
	df := filepath.Join(root, "container", "factory-layer", "Dockerfile")
	if _, err := os.Stat(df); err != nil {
		return res, fmt.Errorf("%w: factory layer Dockerfile missing at %s: %w", ErrDevcontainerBuild, df, err)
	}
	ls := LayerSpec{BaseImage: baseImage, Arch: arch, Libc: "glibc"}
	if u := sanitized.RemoteUser; posixUsernameRe.MatchString(u) && !strings.EqualFold(u, "root") {
		ls.SessionUser, ls.SessionHome = u, "/home/"+u
	}
	if err := ls.Validate(); err != nil {
		return res, fmt.Errorf("%w: %w", ErrDevcontainerBuild, err)
	}
	bArgs := ls.BuildArgs()
	if hasCustomExec {
		args := []string{"build", "--platform", "linux/" + arch, "-f", df, "-t", finalTag}
		for _, k := range slices.Sorted(maps.Keys(bArgs)) {
			args = append(args, "--build-arg", k+"="+bArgs[k])
		}
		if err := run(root, "factory layer build", "docker", append(args, root)...); err != nil {
			return res, err
		}
	} else {
		hc, err := getAPIClient()
		if err != nil {
			return res, fmt.Errorf("%w: factory layer build: %w", ErrDevcontainerBuild, err)
		}
		buildLog, err := BuildImageAPI(ctx, hc, root, filepath.Join("container", "factory-layer", "Dockerfile"), finalTag, "linux/"+arch, bArgs)
		if res.BuildLog += buildLog; err != nil {
			return res, fmt.Errorf("%w: factory layer build: %w", ErrDevcontainerBuild, err)
		}
	}
	return DevcontainerBuildResult{ImageTag: finalTag, CacheKey: cacheKey, IgnoredSettings: sanitized.IgnoredSettings, PostCreateCommand: sanitized.PostCreateCommand, BuildLog: res.BuildLog}, nil
}

func resolveDevcontainerCLI(explicit string) string {
	if explicit == "none" {
		return ""
	}
	if explicit != "" {
		return explicit
	}
	if env := strings.TrimSpace(os.Getenv("ACF_DEVCONTAINER_CLI")); env != "" {
		return env
	}
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "devcontainer")
		if fi, sErr := os.Stat(cand); sErr == nil && !fi.IsDir() && fi.Mode().Perm()&0o111 != 0 {
			return cand
		}
	}
	p, _ := exec.LookPath("devcontainer")
	return p
}

func checkImageExists(ctx context.Context, spec DevcontainerBuildSpec, tag string) (bool, error) {
	if spec.ImageExists != nil {
		return spec.ImageExists(ctx, tag)
	}
	sock := spec.SocketPath
	if sock == "" {
		info, err := DiscoverEngine(ctx, DiscoverOptions{})
		if err != nil {
			return false, err
		}
		sock = info.SocketPath
	}
	hc, err := newSocketHTTPClient(sock, 5*time.Second)
	if err != nil {
		return false, err
	}
	return ImageExistsAPI(ctx, hc, tag)
}

func stripJSONC(src []byte) ([]byte, error) {
	var noC, out bytes.Buffer
	for i := 0; i < len(src); i++ {
		if src[i] == '"' {
			i = writeJSONString(&noC, src, i)
		} else if bytes.HasPrefix(src[i:], []byte("//")) {
			for i+1 < len(src) && src[i+1] != '\n' {
				i++
			}
		} else if bytes.HasPrefix(src[i:], []byte("/*")) {
			end := bytes.Index(src[i+2:], []byte("*/"))
			if end < 0 {
				return nil, errors.New("unterminated block comment")
			}
			i += end + 3
		} else {
			noC.WriteByte(src[i])
		}
	}
	for i, c := 0, noC.Bytes(); i < len(c); i++ {
		if c[i] == '"' {
			i = writeJSONString(&out, c, i)
		} else if r := bytes.TrimLeft(c[i+1:], " \t\r\n"); c[i] != ',' || len(r) == 0 || (r[0] != '}' && r[0] != ']') {
			out.WriteByte(c[i])
		}
	}
	return out.Bytes(), nil
}

func writeJSONString(buf *bytes.Buffer, b []byte, i int) int {
	start := i
	for i++; i < len(b); i++ {
		if b[i] == '\\' {
			i++
		} else if b[i] == '"' {
			buf.Write(b[start : i+1])
			return i
		}
	}
	buf.Write(b[start:])
	return len(b) - 1
}

func resolveDevcontainerPaths(repoDir, cfgSpec string) (string, string, error) {
	if repoDir == "" && cfgSpec != "" {
		repoDir = filepath.Dir(filepath.Dir(cfgSpec))
	}
	absRoot, err1 := filepath.Abs(cmp.Or(repoDir, "."))
	repoRoot, err2 := filepath.EvalSymlinks(absRoot)
	if err := cmp.Or(err1, err2); err != nil {
		return "", "", fmt.Errorf("%w: resolve repo root: %w", ErrDevcontainerConfig, err)
	}
	if relCfg := cmp.Or(cfgSpec, filepath.Join(".devcontainer", "devcontainer.json")); !filepath.IsAbs(relCfg) {
		cfgPath, err := confinePath(repoRoot, repoRoot, relCfg)
		return repoRoot, cfgPath, err
	}
	if realCfg, err := filepath.EvalSymlinks(cfgSpec); err == nil && withinRoot(repoRoot, realCfg) {
		return repoRoot, realCfg, nil
	}
	return "", "", fmt.Errorf("%w: config path %q escapes repository root", ErrDevcontainerConfig, cfgSpec)
}

func confinePath(repoRoot, baseDir, rel string) (string, error) {
	if filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: path %q must be relative to repository root", ErrDevcontainerConfig, rel)
	}
	absRoot, err1 := filepath.Abs(repoRoot)
	absTarget, err2 := filepath.Abs(filepath.Join(baseDir, rel))
	realRoot, err3 := filepath.EvalSymlinks(absRoot)
	realTarget, err4 := filepath.EvalSymlinks(absTarget)
	if err := cmp.Or(err1, err2, err3, err4); err != nil || !withinRoot(absRoot, absTarget) || !withinRoot(realRoot, realTarget) {
		return "", fmt.Errorf("%w: resolve path %q: %v", ErrDevcontainerConfig, rel, cmp.Or(err, errors.New("escapes repository root")))
	}
	return realTarget, nil
}

func confineAndResolveConfig(repoRoot, cfgDir string, s SanitizedDevcontainer) (dfPath, ctxPath string, tmpCfg []byte, err error) {
	clone := maps.Clone(s.Raw)
	bc, _ := clone["build"].(map[string]any)
	if bc != nil {
		bc = maps.Clone(bc)
		clone["build"] = bc
	}
	for _, it := range []dcField{{bc, "dockerfile", &dfPath}, {bc, "context", &ctxPath}, {clone, "dockerFile", &dfPath}, {clone, "context", &ctxPath}} {
		if raw := stringField(it.m, it.k); raw != "" {
			p, err := confinePath(repoRoot, cfgDir, raw)
			if err != nil {
				return "", "", nil, err
			}
			it.m[it.k], *it.s = p, cmp.Or(*it.s, p)
		}
	}
	if dfPath != "" && ctxPath == "" {
		if ctxPath, err = confinePath(repoRoot, cfgDir, "."); err != nil {
			return "", "", nil, err
		}
	}
	if bc != nil && stringField(bc, "dockerfile") != "" && stringField(bc, "context") == "" {
		bc["context"] = ctxPath
	}
	if stringField(clone, "dockerFile") != "" && stringField(clone, "context") == "" {
		clone["context"] = ctxPath
	}
	tmpCfg, _ = json.Marshal(clone)
	return dfPath, ctxPath, tmpCfg, nil
}

func withinRoot(root, target string) bool {
	r, err := filepath.Rel(root, target)
	return err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator))
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func isEmptyValue(v any) bool {
	b, _ := json.Marshal(v)
	return slices.Contains([]string{"null", `""`, "[]", "{}", "false"}, string(b)) || len(strings.TrimSpace(strings.Trim(string(b), `"`))) == 0
}

func inspectHostFlags(v any, checkFlags bool) (flags []string) {
	raw, _ := json.Marshal(v)
	s := strings.ToLower(string(raw))
	if strings.Contains(s, "docker.sock") || strings.Contains(s, "podman.sock") {
		flags = append(flags, "docker.sock")
	}
	if !checkFlags {
		return flags
	}
	for _, f := range []string{"--privileged", "--secret", "--output"} {
		if strings.Contains(s, f) {
			flags = append(flags, f)
		}
	}
	if strings.Contains(s, "--net=host") || strings.Contains(s, "--network=host") || (strings.Contains(s, `"host"`) && strings.Contains(s, "--net")) {
		flags = append(flags, "--net=host")
	}
	return flags
}
