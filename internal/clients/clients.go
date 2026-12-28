package clients

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
)

type Harness string
type ProjectKind string

const (
	HarnessClaude          Harness     = "claude"
	HarnessAgy             Harness     = "agy"
	ProjectGit             ProjectKind = "git"
	ProjectPlainFolder     ProjectKind = "plain-folder"
	DefaultMemoryMB                    = 2048
	DefaultServiceMemoryMB             = 512
	DefaultCPUs                        = 2.0
	DefaultPIDs                        = 512
)

var (
	ErrInvalidProfile = errors.New("invalid client profile")
	ErrImmutableID    = errors.New("client id is immutable")
	ErrClientExists   = errors.New("client profile already exists")
	ErrClientNotFound = errors.New("client profile not found")

	idRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	volRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,127}$`)
	secretRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// Require alphabetic or punycode TLD so non-canonical IPv4 forms (0177.0.0.1, 127.1, 0x7f.0.0.1) never match.
	fqdnRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+([a-z]{2,63}|xn--[a-z0-9-]{1,59})$`)
)

type Project struct {
	Name                 string      `json:"name,omitempty"`
	Path                 string      `json:"path"`
	Kind                 ProjectKind `json:"kind"`
	SnapshotExcludes     []string    `json:"snapshot_excludes,omitempty"`
	SnapshotMaxFileBytes int64       `json:"snapshot_max_file_bytes,omitempty"`
}

type ResourceLimits struct {
	MemoryMB        int     `json:"memory_mb"`
	ServiceMemoryMB int     `json:"service_memory_mb"`
	CPUs            float64 `json:"cpus"`
	PIDs            int     `json:"pids"`
}

type ServiceSpec struct {
	Name        string `json:"name"`
	Image       string `json:"image"`
	PersistData bool   `json:"persist_data,omitempty"`
	MemoryMB    int    `json:"memory_mb,omitempty"`
}

type Dependencies struct {
	HostPorts   []int         `json:"host_ports,omitempty"`
	ExternalTCP []string      `json:"external_tcp,omitempty"`
	Services    []ServiceSpec `json:"services,omitempty"`
}

type GitPolicy struct {
	SSHHostAlias          string `json:"ssh_host_alias,omitempty"`
	GHConfigDir           string `json:"gh_config_dir,omitempty"`
	AutoApproveTicketPush bool   `json:"auto_approve_ticket_push"`
	RequireBlindReview    *bool  `json:"require_blind_review"`
}

func (g GitPolicy) BlindReviewRequired() bool {
	return g.RequireBlindReview == nil || *g.RequireBlindReview
}
func BoolPtr(v bool) *bool { return &v }

type Profile struct {
	ID               string             `json:"id"`
	Name             string             `json:"name"`
	Color            string             `json:"color,omitempty"`
	Root             string             `json:"root"`
	Projects         []Project          `json:"projects,omitempty"`
	DefaultHarness   Harness            `json:"default_harness"`
	DefaultBaseImage string             `json:"default_base_image,omitempty"`
	LoginVolumes     map[Harness]string `json:"login_volumes"`
	Limits           ResourceLimits     `json:"limits"`
	Allowlist        []string           `json:"allowlist"`
	Dependencies     Dependencies       `json:"dependencies,omitempty"`
	SecretNames      []string           `json:"secret_names,omitempty"`
	GitPolicy        GitPolicy          `json:"git_policy"`
}

type Record struct {
	Profile      Profile `json:"profile"`
	Broken       bool    `json:"broken"`
	BrokenReason string  `json:"broken_reason,omitempty"`
}

// DefaultAllowlist returns SPIKE-01 Section 6 required outbound host:port endpoints for h.
func DefaultAllowlist(h Harness) []string {
	switch h {
	case HarnessClaude:
		return []string{"api.anthropic.com:443", "claude.ai:443", "claude.com:443", "platform.claude.com:443"}
	case HarnessAgy:
		return []string{
			"accounts.google.com:443", "oauth2.googleapis.com:443", "antigravity.google:443",
			"www.googleapis.com:443", "cloudcode-pa.googleapis.com:443",
			"daily-cloudcode-pa.googleapis.com:443", "aicode.googleapis.com:443",
		}
	default:
		return nil
	}
}

type StoreOptions struct {
	DataDir string
	HomeDir string
}

type Store struct {
	mu          sync.Mutex
	dataDir     string
	dataDirReal string
	homeDir     string
	homeDirReal string
}

func NewStore(opts StoreOptions) (*Store, error) {
	if strings.TrimSpace(opts.DataDir) == "" {
		return nil, errors.New("clients store requires non-empty DataDir")
	}
	dataAbs, err := filepath.Abs(opts.DataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve DataDir: %w", err)
	}
	dataReal, err := canonicalExistingPrefix(dataAbs)
	if err != nil {
		return nil, fmt.Errorf("canonicalize DataDir: %w", err)
	}
	home := strings.TrimSpace(opts.HomeDir)
	if home == "" {
		home, err = os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return nil, fmt.Errorf("resolve user home directory: %w", cmp.Or(err, errors.New("empty home directory")))
		}
	}
	homeAbs, err := filepath.Abs(home)
	if err != nil {
		return nil, fmt.Errorf("resolve HomeDir: %w", err)
	}
	homeReal, err := canonicalExistingPrefix(homeAbs)
	if err != nil {
		return nil, fmt.Errorf("canonicalize HomeDir: %w", err)
	}
	return &Store{
		dataDir:     filepath.Clean(dataAbs),
		dataDirReal: dataReal,
		homeDir:     filepath.Clean(homeAbs),
		homeDirReal: homeReal,
	}, nil
}

func (s *Store) clientsDir() string { return filepath.Join(s.dataDir, "clients") }

func (s *Store) pathFor(id string) (string, error) {
	if !idRe.MatchString(id) {
		return "", fmt.Errorf("%w: invalid id %q", ErrInvalidProfile, id)
	}
	return filepath.Join(s.clientsDir(), id+".json"), nil
}

func (s *Store) Create(p Profile) (Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.upsertLocked(p.ID, p, false)
}

func (s *Store) Update(id string, p Profile) (Profile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.upsertLocked(id, p, true)
}

func (s *Store) Get(id string) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.pathFor(id)
	if err != nil {
		return Record{}, err
	}
	p, err := readProfileFile(path, id)
	if errors.Is(err, os.ErrNotExist) {
		return Record{}, fmt.Errorf("%w: %s", ErrClientNotFound, id)
	}
	if err != nil {
		return Record{}, err
	}
	all, err := s.loadAllLocked()
	if err != nil {
		return Record{}, err
	}
	return s.toRecord(p, othersOf(all, p.ID)), nil
}

func (s *Store) List() ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	profiles, err := s.loadAllLocked()
	if err != nil {
		return nil, err
	}
	out := make([]Record, len(profiles))
	for i, p := range profiles {
		out[i] = s.toRecord(p, othersOf(profiles, p.ID))
	}
	return out, nil
}

func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	path, err := s.pathFor(id)
	if err != nil {
		return err
	}
	if err := os.Remove(path); errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %s", ErrClientNotFound, id)
	} else {
		return err
	}
}

func (s *Store) upsertLocked(id string, p Profile, update bool) (Profile, error) {
	dst, err := s.pathFor(id)
	if err != nil {
		return Profile{}, err
	}
	if update && p.ID != id {
		return Profile{}, fmt.Errorf("%w: cannot change %q to %q", ErrImmutableID, id, p.ID)
	}
	_, statErr := os.Stat(dst)
	if !update {
		if statErr == nil {
			return Profile{}, fmt.Errorf("%w: %s", ErrClientExists, id)
		}
		if !errors.Is(statErr, os.ErrNotExist) {
			return Profile{}, statErr
		}
	} else {
		if errors.Is(statErr, os.ErrNotExist) {
			return Profile{}, fmt.Errorf("%w: %s", ErrClientNotFound, id)
		}
		if statErr != nil {
			return Profile{}, statErr
		}
	}
	p = cloneProfile(p)
	applyDefaults(&p)
	if err := validateAndNormalizeFields(&p); err != nil {
		return Profile{}, err
	}
	existing, err := s.loadAllLocked()
	if err != nil {
		return Profile{}, err
	}
	if err := s.validateRoot(p.Root, othersOf(existing, p.ID)); err != nil {
		return Profile{}, err
	}
	p.Root = filepath.Clean(p.Root)
	dir := s.clientsDir()
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return Profile{}, err
	}
	if err := errors.Join(os.MkdirAll(dir, 0o700), os.Chmod(dir, 0o700)); err != nil {
		return Profile{}, err
	}
	tmp, err := os.CreateTemp(dir, p.ID+".*.tmp")
	if err != nil {
		return Profile{}, err
	}
	tmpName := tmp.Name()
	_, wErr := tmp.Write(append(data, '\n'))
	if err := errors.Join(tmp.Chmod(0o600), wErr, tmp.Sync(), tmp.Close()); err != nil {
		_ = os.Remove(tmpName)
		return Profile{}, err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return Profile{}, err
	}
	return p, nil
}

func cloneProfile(p Profile) Profile {
	p.Projects = slices.Clone(p.Projects)
	for i := range p.Projects {
		p.Projects[i].SnapshotExcludes = slices.Clone(p.Projects[i].SnapshotExcludes)
	}
	if p.LoginVolumes != nil {
		m := make(map[Harness]string, len(p.LoginVolumes))
		for k, v := range p.LoginVolumes {
			m[k] = v
		}
		p.LoginVolumes = m
	}
	p.Allowlist = slices.Clone(p.Allowlist)
	p.Dependencies.HostPorts = slices.Clone(p.Dependencies.HostPorts)
	p.Dependencies.ExternalTCP = slices.Clone(p.Dependencies.ExternalTCP)
	p.Dependencies.Services = slices.Clone(p.Dependencies.Services)
	p.SecretNames = slices.Clone(p.SecretNames)
	if p.GitPolicy.RequireBlindReview != nil {
		p.GitPolicy.RequireBlindReview = BoolPtr(*p.GitPolicy.RequireBlindReview)
	}
	return p
}

func applyDefaults(p *Profile) {
	p.DefaultHarness = cmp.Or(p.DefaultHarness, HarnessClaude)
	p.Limits = ResourceLimits{
		MemoryMB:        cmp.Or(p.Limits.MemoryMB, DefaultMemoryMB),
		ServiceMemoryMB: cmp.Or(p.Limits.ServiceMemoryMB, DefaultServiceMemoryMB),
		CPUs:            cmp.Or(p.Limits.CPUs, DefaultCPUs),
		PIDs:            cmp.Or(p.Limits.PIDs, DefaultPIDs),
	}
	if p.GitPolicy.RequireBlindReview == nil {
		p.GitPolicy.RequireBlindReview = BoolPtr(true)
	}
	if p.LoginVolumes == nil {
		p.LoginVolumes = make(map[Harness]string, 2)
	}
	for _, h := range []Harness{HarnessClaude, HarnessAgy} {
		if _, ok := p.LoginVolumes[h]; !ok {
			p.LoginVolumes[h] = "login-" + p.ID + "-" + string(h)
		}
	}
}

func (s *Store) loadAllLocked() ([]Profile, error) {
	dir := s.clientsDir()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Profile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		p, err := readProfileFile(filepath.Join(dir, e.Name()), strings.TrimSuffix(e.Name(), ".json"))
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func readProfileFile(path, wantID string) (Profile, error) {
	if !idRe.MatchString(wantID) {
		return Profile{}, fmt.Errorf("%w: client profile %s has invalid id %q", ErrInvalidProfile, path, wantID)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return Profile{}, err
	}
	if !fi.Mode().IsRegular() {
		return Profile{}, fmt.Errorf("client profile %s must be a regular file", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Profile{}, err
	}
	var p Profile
	if err := json.Unmarshal(b, &p); err != nil {
		return Profile{}, fmt.Errorf("malformed client profile %s: %w", path, err)
	}
	if p.ID != wantID {
		return Profile{}, fmt.Errorf("client profile %s has id %q, want %q", path, p.ID, wantID)
	}
	return p, nil
}

func othersOf(all []Profile, id string) []Profile {
	out := make([]Profile, 0, len(all))
	for _, p := range all {
		if p.ID != id {
			out = append(out, p)
		}
	}
	return out
}

func (s *Store) toRecord(p Profile, others []Profile) Record {
	rec := Record{Profile: p}
	if err := s.validateRoot(p.Root, others); err != nil {
		rec.Broken, rec.BrokenReason = true, err.Error()
	}
	return rec
}

func validateAndNormalizeFields(p *Profile) error {
	if !idRe.MatchString(p.ID) {
		return fmt.Errorf("%w: invalid id %q", ErrInvalidProfile, p.ID)
	}
	if strings.TrimSpace(p.Name) == "" {
		return fmt.Errorf("%w: name is required", ErrInvalidProfile)
	}
	if p.DefaultHarness != HarnessClaude && p.DefaultHarness != HarnessAgy {
		return fmt.Errorf("%w: unsupported default_harness %q", ErrInvalidProfile, p.DefaultHarness)
	}
	if p.Limits.MemoryMB <= 0 || p.Limits.ServiceMemoryMB <= 0 || p.Limits.PIDs <= 0 ||
		math.IsNaN(p.Limits.CPUs) || math.IsInf(p.Limits.CPUs, 0) || p.Limits.CPUs <= 0 {
		return fmt.Errorf("%w: resource limits must be finite positive numbers", ErrInvalidProfile)
	}
	if len(p.Allowlist) == 0 {
		return fmt.Errorf("%w: allowlist cannot be empty", ErrInvalidProfile)
	}
	for i, entry := range p.Allowlist {
		norm, err := normalizeHostPort(entry)
		if err != nil {
			return fmt.Errorf("%w: allowlist %q: %v", ErrInvalidProfile, entry, err)
		}
		p.Allowlist[i] = norm
	}
	for i, ext := range p.Dependencies.ExternalTCP {
		norm, err := normalizeHostPort(ext)
		if err != nil {
			return fmt.Errorf("%w: external_tcp %q: %v", ErrInvalidProfile, ext, err)
		}
		p.Dependencies.ExternalTCP[i] = norm
	}
	// Per runtime.md, reusing a login volume across clients is allowed (warned/audited in T-11/T-16),
	// so we validate harness keys and safe Docker volume syntax rather than enforcing global uniqueness.
	for h, vol := range p.LoginVolumes {
		if h != HarnessClaude && h != HarnessAgy {
			return fmt.Errorf("%w: unsupported login_volumes harness %q", ErrInvalidProfile, h)
		}
		if !volRe.MatchString(vol) || strings.Contains(vol, "..") {
			return fmt.Errorf("%w: invalid login volume name %q", ErrInvalidProfile, vol)
		}
	}
	if _, ok := p.LoginVolumes[p.DefaultHarness]; !ok {
		return fmt.Errorf("%w: missing login volume for default_harness %q", ErrInvalidProfile, p.DefaultHarness)
	}
	seenProjects := make(map[string]bool, len(p.Projects))
	for i, pr := range p.Projects {
		if pr.Kind != ProjectGit && pr.Kind != ProjectPlainFolder {
			return fmt.Errorf("%w: invalid project kind %q", ErrInvalidProfile, pr.Kind)
		}
		if pr.Path == "" || strings.TrimSpace(pr.Path) != pr.Path || !filepath.IsLocal(pr.Path) || hasDotDot(pr.Path) || hasSSHSegment(pr.Path) {
			return fmt.Errorf("%w: invalid project path %q", ErrInvalidProfile, pr.Path)
		}
		if pr.SnapshotMaxFileBytes < 0 {
			return fmt.Errorf("%w: negative snapshot_max_file_bytes for project %q", ErrInvalidProfile, pr.Path)
		}
		cleaned := filepath.Clean(pr.Path)
		key := foldPath(cleaned)
		if seenProjects[key] {
			return fmt.Errorf("%w: duplicate project path %q", ErrInvalidProfile, cleaned)
		}
		seenProjects[key] = true
		p.Projects[i].Path = cleaned
	}
	for _, port := range p.Dependencies.HostPorts {
		if port < 1 || port > 65535 {
			return fmt.Errorf("%w: invalid host_port %d", ErrInvalidProfile, port)
		}
	}
	for _, svc := range p.Dependencies.Services {
		if strings.TrimSpace(svc.Name) == "" || strings.TrimSpace(svc.Image) == "" || svc.MemoryMB < 0 {
			return fmt.Errorf("%w: invalid service dependency %+v", ErrInvalidProfile, svc)
		}
	}
	for _, s := range p.SecretNames {
		if !secretRe.MatchString(s) {
			return fmt.Errorf("%w: invalid secret name %q (must match env-var identifier)", ErrInvalidProfile, s)
		}
	}
	if alias := p.GitPolicy.SSHHostAlias; alias != "" {
		if strings.TrimSpace(alias) != alias || strings.HasPrefix(alias, "-") || strings.ContainsAny(alias, " \t\r\n") {
			return fmt.Errorf("%w: invalid ssh_host_alias %q", ErrInvalidProfile, alias)
		}
	}
	return nil
}

func normalizeHostPort(raw string) (string, error) {
	if raw != strings.TrimSpace(raw) {
		return "", errors.New("surrounding whitespace")
	}
	host, portStr, err := net.SplitHostPort(raw)
	if err != nil {
		return "", errors.New("must be host:port")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != portStr {
		return "", fmt.Errorf("invalid port %q", portStr)
	}
	h := strings.ToLower(host)
	if _, err := netip.ParseAddr(h); err == nil {
		return "", errors.New("raw IPs are forbidden")
	}
	if len(h) > 253 || !fqdnRe.MatchString(h) {
		return "", fmt.Errorf("invalid hostname %q", host)
	}
	if h == "github.com" || strings.HasSuffix(h, ".github.com") {
		return "", errors.New("GitHub hosts forbidden on egress allowlist")
	}
	return net.JoinHostPort(h, portStr), nil
}

func (s *Store) validateRoot(root string, others []Profile) error {
	if strings.TrimSpace(root) == "" || root != strings.TrimSpace(root) || !filepath.IsAbs(root) || hasDotDot(root) {
		return fmt.Errorf("%w: root %q must be a clean absolute path", ErrInvalidProfile, root)
	}
	clean := filepath.Clean(root)
	if clean == string(filepath.Separator) || hasSSHSegment(clean) {
		return fmt.Errorf("%w: forbidden root %q", ErrInvalidProfile, clean)
	}
	fi, err := os.Lstat(clean)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("%w: root %q must be an existing non-symlink directory", ErrInvalidProfile, clean)
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil || resolved != clean {
		return fmt.Errorf("%w: root %q traverses a symlink", ErrInvalidProfile, clean)
	}
	if containsSSHEntry(clean) {
		return fmt.Errorf("%w: root %q cannot contain .ssh", ErrInvalidProfile, clean)
	}
	for _, hc := range []string{s.homeDir, s.homeDirReal} {
		if hc == "" {
			continue
		}
		if sameOrParent(clean, hc) || pathsOverlap(clean, filepath.Join(hc, ".ssh")) {
			return fmt.Errorf("%w: root %q cannot be/surround home or overlap ~/.ssh", ErrInvalidProfile, clean)
		}
	}
	for _, dc := range []string{s.dataDir, s.dataDirReal} {
		if dc != "" && pathsOverlap(clean, dc) {
			return fmt.Errorf("%w: root %q cannot overlap factory data directory", ErrInvalidProfile, clean)
		}
	}
	for _, other := range others {
		if strings.TrimSpace(other.Root) == "" || !filepath.IsAbs(other.Root) {
			continue
		}
		oClean := filepath.Clean(other.Root)
		if pathsOverlap(clean, oClean) {
			return fmt.Errorf("%w: root %q overlaps client %q", ErrInvalidProfile, clean, other.ID)
		}
		if oReal, err := canonicalExistingPrefix(oClean); err == nil && pathsOverlap(clean, oReal) {
			return fmt.Errorf("%w: root %q overlaps client %q", ErrInvalidProfile, clean, other.ID)
		}
	}
	return nil
}

func hasDotDot(p string) bool {
	return slices.Contains(strings.Split(filepath.ToSlash(p), "/"), "..")
}

func hasSSHSegment(p string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if strings.EqualFold(seg, ".ssh") {
			return true
		}
	}
	return false
}

func containsSSHEntry(dir string) bool {
	if _, err := os.Lstat(filepath.Join(dir, ".ssh")); err == nil || !errors.Is(err, os.ErrNotExist) {
		return true
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return true
	}
	for _, e := range entries {
		if strings.EqualFold(e.Name(), ".ssh") {
			return true
		}
	}
	return false
}

func canonicalExistingPrefix(p string) (string, error) {
	cur := filepath.Clean(p)
	var tail []string
	for {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, tail...)
			return filepath.Join(parts...), nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return cur, nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
	}
}

func foldPath(p string) string {
	c := filepath.Clean(p)
	if goruntime.GOOS == "darwin" {
		return strings.ToLower(c)
	}
	return c
}

func sameOrParent(candidate, target string) bool {
	a, b := foldPath(candidate), foldPath(target)
	if a == b || pathIsParent(a, b) {
		return true
	}
	if fiA, errA := os.Stat(candidate); errA == nil {
		for cur := target; ; cur = filepath.Dir(cur) {
			if fiB, errB := os.Stat(cur); errB == nil && os.SameFile(fiA, fiB) {
				return true
			}
			if filepath.Dir(cur) == cur {
				break
			}
		}
	}
	return false
}

func pathIsParent(parent, child string) bool {
	sep := string(filepath.Separator)
	return strings.HasPrefix(child, parent+sep) || (parent == sep && child != sep)
}

func pathsOverlap(a, b string) bool {
	return sameOrParent(a, b) || sameOrParent(b, a)
}
