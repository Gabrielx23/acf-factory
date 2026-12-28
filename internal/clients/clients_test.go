package clients

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func setupTestStore(t *testing.T) (base, home, dataDir string, st *Store) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, dataDir = filepath.Join(base, "users/dev"), filepath.Join(base, "factory/data")
	for _, d := range []string{home, filepath.Join(home, ".ssh"), dataDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	st, err = NewStore(StoreOptions{DataDir: dataDir, HomeDir: home})
	if err != nil {
		t.Fatal(err)
	}
	return base, home, dataDir, st
}

func mkDir(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func sampleProfile(id, root string) Profile {
	return Profile{
		ID: id, Name: "Client " + id, Root: root, DefaultHarness: HarnessClaude,
		Allowlist: DefaultAllowlist(HarnessClaude), SecretNames: []string{"DB_PASSWORD"},
		Projects: []Project{
			{Name: "app", Path: "app", Kind: ProjectGit},
			{Name: "docs", Path: "docs", Kind: ProjectPlainFolder, SnapshotExcludes: []string{"dist"}, SnapshotMaxFileBytes: 4096},
		},
	}
}

func TestStoreLifecycleDefaultsAndPermissions(t *testing.T) {
	if _, err := NewStore(StoreOptions{}); err == nil {
		t.Fatal("empty DataDir should fail")
	}
	// Verify SPIKE-01 default allowlists.
	if !slices.Equal(DefaultAllowlist(HarnessClaude), []string{"api.anthropic.com:443", "claude.ai:443", "claude.com:443", "platform.claude.com:443"}) {
		t.Fatalf("unexpected claude default allowlist: %v", DefaultAllowlist(HarnessClaude))
	}
	if len(DefaultAllowlist(HarnessAgy)) != 7 || DefaultAllowlist("unknown") != nil {
		t.Fatalf("unexpected agy/unknown default allowlist")
	}

	_, home, dataDir, st := setupTestStore(t)
	rootInHome := mkDir(t, filepath.Join(home, "clients/acme"))
	rootB := mkDir(t, filepath.Join(home, "clients/acme-2"))

	p := sampleProfile("acme", rootInHome)
	p.DefaultHarness = "" // Verify empty DefaultHarness defaults to HarnessClaude.
	origAllow := []string{"API.Anthropic.COM:443"}
	origVols := map[Harness]string{HarnessClaude: "custom-claude-vol"}
	p.LoginVolumes = origVols
	p.Allowlist = origAllow
	p.Dependencies = Dependencies{
		HostPorts:   []int{5432, 6379},
		ExternalTCP: []string{"DB.Example.COM:5432"},
		Services:    []ServiceSpec{{Name: "pg", Image: "postgres:16", PersistData: true, MemoryMB: 512}},
	}
	p.GitPolicy.SSHHostAlias = "github-acme"

	got, err := st.Create(p)
	if err != nil {
		t.Fatalf("create inside $HOME: %v", err)
	}
	if got.DefaultHarness != HarnessClaude || origAllow[0] != "API.Anthropic.COM:443" || len(origVols) != 1 {
		t.Fatalf("default harness or caller input immutability violated: harness=%q allow=%v vols=%v", got.DefaultHarness, origAllow, origVols)
	}
	if got.Limits.MemoryMB != DefaultMemoryMB || got.Limits.ServiceMemoryMB != DefaultServiceMemoryMB || got.Limits.CPUs != DefaultCPUs || got.Limits.PIDs != DefaultPIDs {
		t.Fatalf("unexpected default limits: %+v", got.Limits)
	}
	if !got.GitPolicy.BlindReviewRequired() || got.GitPolicy.AutoApproveTicketPush {
		t.Fatalf("unexpected git policy defaults: %+v", got.GitPolicy)
	}
	if got.LoginVolumes[HarnessClaude] != "custom-claude-vol" || got.LoginVolumes[HarnessAgy] != "login-acme-agy" {
		t.Fatalf("unexpected login volumes: %+v", got.LoginVolumes)
	}
	if got.Allowlist[0] != "api.anthropic.com:443" || got.Dependencies.ExternalTCP[0] != "db.example.com:5432" {
		t.Fatalf("expected lowercase canonical hostnames: %v / %v", got.Allowlist, got.Dependencies.ExternalTCP)
	}
	if dfi, err := os.Stat(filepath.Join(dataDir, "clients")); err != nil || dfi.Mode().Perm() != 0o700 {
		t.Fatalf("clients dir mode = (%v, %v); want 0700", dfi, err)
	}
	rawJSON, err := os.ReadFile(filepath.Join(dataDir, "clients/acme.json"))
	if err != nil || !strings.Contains(string(rawJSON), "\n  \"id\": \"acme\"") {
		t.Fatalf("expected pretty-printed JSON, got: %q (err=%v)", string(rawJSON), err)
	}
	if fi, err := os.Stat(filepath.Join(dataDir, "clients/acme.json")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("profile mode = (%v, %v); want 0600", fi, err)
	}
	if rec, err := st.Get("acme"); err != nil || rec.Broken || rec.Profile.ID != "acme" {
		t.Fatalf("get healthy = (%+v, %v)", rec, err)
	}
	if _, err := st.Create(sampleProfile("acme", rootB)); !errors.Is(err, ErrClientExists) {
		t.Fatalf("duplicate create = %v; want ErrClientExists", err)
	}
	if _, err := st.Create(sampleProfile("acme-2", rootB)); err != nil {
		t.Fatalf("sibling prefix dir acme-2 rejected: %v", err)
	}
	got.Name = "Acme Renamed"
	got.GitPolicy.RequireBlindReview = BoolPtr(false)
	got.Allowlist = DefaultAllowlist(HarnessAgy)
	got.Projects = append(got.Projects, Project{Name: "api", Path: "services/api", Kind: ProjectGit})
	if up, err := st.Update("acme", got); err != nil || up.Name != "Acme Renamed" || up.ID != "acme" || up.GitPolicy.BlindReviewRequired() || len(up.Projects) != 3 {
		t.Fatalf("update = (%+v, %v)", up, err)
	}
	if _, err := st.Update("missing", sampleProfile("missing", rootB)); !errors.Is(err, ErrClientNotFound) {
		t.Fatalf("update missing = %v; want ErrClientNotFound", err)
	}
	mut := got
	mut.ID = "other"
	if _, err := st.Update("acme", mut); !errors.Is(err, ErrImmutableID) {
		t.Fatalf("immutable id = %v; want ErrImmutableID", err)
	}
	if err := st.Delete("acme"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := os.Stat(rootInHome); err != nil {
		t.Fatalf("delete must leave client root intact on disk: %v", err)
	}
	if err := st.Delete("acme"); !errors.Is(err, ErrClientNotFound) {
		t.Fatalf("delete missing = %v; want ErrClientNotFound", err)
	}
	if _, err := st.Get("acme"); !errors.Is(err, ErrClientNotFound) {
		t.Fatalf("get deleted = %v; want ErrClientNotFound", err)
	}
}

func TestRootValidationAndNonexistentSymlinkDataDir(t *testing.T) {
	base, home, dataDir, st := setupTestStore(t)
	existing := mkDir(t, filepath.Join(base, "clients/northwind"))
	if _, err := st.Create(sampleProfile("northwind", existing)); err != nil {
		t.Fatal(err)
	}
	notDir := filepath.Join(base, "file.txt")
	_ = os.WriteFile(notDir, []byte("x"), 0o600)
	symTarget := mkDir(t, filepath.Join(base, "sym-target"))
	symRoot, symParent := filepath.Join(base, "sym-root"), filepath.Join(base, "sym-parent")
	_ = os.Symlink(symTarget, symRoot)
	_ = os.Symlink(symTarget, symParent)
	_ = mkDir(t, filepath.Join(symTarget, "child"))
	hasSSHDir := mkDir(t, filepath.Join(base, "has-ssh-dir"))
	_ = os.MkdirAll(filepath.Join(hasSSHDir, ".ssh"), 0o700)
	hasSSHFile := mkDir(t, filepath.Join(base, "has-ssh-file"))
	_ = os.WriteFile(filepath.Join(hasSSHFile, ".ssh"), []byte("x"), 0o600)
	hasUpperSSH := mkDir(t, filepath.Join(base, "has-upper-ssh"))
	_ = os.MkdirAll(filepath.Join(hasUpperSSH, ".SSH"), 0o700)

	bad := []struct{ name, root string }{
		{"empty", ""}, {"relative", "rel/dir"}, {"missing", filepath.Join(base, "nope")}, {"not-dir", notDir},
		{"dotdot", filepath.Join(base, "clients") + "/../clients"}, {"fs-root", "/"},
		{"home", home}, {"surrounds-home", filepath.Join(base, "users")},
		{"symlink-root", symRoot}, {"symlink-ancestor", filepath.Join(symParent, "child")},
		{"dot-ssh", filepath.Join(home, ".ssh")}, {"inside-ssh", mkDir(t, filepath.Join(home, ".ssh/sub"))},
		{"contains-ssh-dir", hasSSHDir}, {"contains-ssh-file", hasSSHFile}, {"contains-upper-ssh", hasUpperSSH},
		{"identical-client", existing}, {"nested-client", mkDir(t, filepath.Join(existing, "sub"))}, {"surrounds-client", filepath.Join(base, "clients")},
		{"identical-data", dataDir}, {"nested-data", mkDir(t, filepath.Join(dataDir, "sub"))}, {"surrounds-data", filepath.Join(base, "factory")},
	}
	if goruntime.GOOS == "darwin" {
		bad = append(bad,
			struct{ name, root string }{"upper-home", strings.ToUpper(home)},
			struct{ name, root string }{"upper-client", filepath.Join(base, "clients/NORTHWIND")},
			struct{ name, root string }{"upper-ssh-seg", filepath.Join(home, ".SSH")},
		)
	}
	for _, tc := range bad {
		if _, err := st.Create(sampleProfile("c-"+tc.name, tc.root)); !errors.Is(err, ErrInvalidProfile) {
			t.Errorf("%s (%q): err = %v; want ErrInvalidProfile", tc.name, tc.root, err)
		}
	}

	// Nonexistent DataDir under a symlinked parent must still reject a client root surrounding its real path (S-25).
	realApp := mkDir(t, filepath.Join(base, "real-app"))
	symApp := filepath.Join(base, "sym-app")
	_ = os.Symlink(realApp, symApp)
	st2, err := NewStore(StoreOptions{DataDir: filepath.Join(symApp, "future-data"), HomeDir: home})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st2.Create(sampleProfile("overlap-real", realApp)); !errors.Is(err, ErrInvalidProfile) {
		t.Fatalf("root surrounding symlinked nonexistent DataDir err = %v; want ErrInvalidProfile", err)
	}
}

func TestFieldAllowlistBrokenRootAndCorruptProfiles(t *testing.T) {
	base, _, dataDir, st := setupTestStore(t)
	rootA, rootB, rootC, rootD := mkDir(t, filepath.Join(base, "ra")), mkDir(t, filepath.Join(base, "rb")), mkDir(t, filepath.Join(base, "rc")), mkDir(t, filepath.Join(base, "rd"))
	mut := func(fn func(*Profile)) Profile { p := sampleProfile("harbor", rootA); fn(&p); return p }
	bad := []Profile{
		mut(func(p *Profile) { p.ID = "" }), mut(func(p *Profile) { p.ID = "../evil" }), mut(func(p *Profile) { p.ID = "Upper" }),
		mut(func(p *Profile) { p.Name = "   " }),
		mut(func(p *Profile) { p.Allowlist = nil }), mut(func(p *Profile) { p.Allowlist = []string{"api.anthropic.com"} }),
		mut(func(p *Profile) { p.Allowlist = []string{"api.anthropic.com:0"} }), mut(func(p *Profile) { p.Allowlist = []string{"api.anthropic.com:70000"} }),
		mut(func(p *Profile) { p.Allowlist = []string{"1.2.3.4:443"} }), mut(func(p *Profile) { p.Allowlist = []string{"[::1]:443"} }),
		mut(func(p *Profile) { p.Allowlist = []string{"0177.0.0.1:443"} }), mut(func(p *Profile) { p.Allowlist = []string{"127.1:443"} }),
		mut(func(p *Profile) { p.Allowlist = []string{"0x7f.0.0.1:443"} }),
		mut(func(p *Profile) { p.Allowlist = []string{"github.com:443"} }), mut(func(p *Profile) { p.Allowlist = []string{"api.github.com:443"} }),
		mut(func(p *Profile) { p.Allowlist = []string{"uploads.github.com:443"} }),
		mut(func(p *Profile) { p.DefaultHarness = "other" }),
		mut(func(p *Profile) { p.LoginVolumes = map[Harness]string{"bad": "v"} }),
		mut(func(p *Profile) { p.LoginVolumes = map[Harness]string{HarnessClaude: "../bad"} }),
		mut(func(p *Profile) { p.Projects = []Project{{Path: "a", Kind: "svn"}} }),
		mut(func(p *Profile) { p.Projects = []Project{{Path: "../x", Kind: ProjectGit}} }),
		mut(func(p *Profile) { p.Projects = []Project{{Path: "/abs", Kind: ProjectGit}} }),
		mut(func(p *Profile) { p.Projects = []Project{{Path: "   ", Kind: ProjectGit}} }),
		mut(func(p *Profile) { p.Projects = []Project{{Path: ".ssh", Kind: ProjectGit}} }),
		mut(func(p *Profile) {
			p.Projects = []Project{{Path: "dup", Kind: ProjectGit}, {Path: "dup", Kind: ProjectGit}}
		}),
		mut(func(p *Profile) {
			p.Projects = []Project{{Path: "a", Kind: ProjectPlainFolder, SnapshotMaxFileBytes: -1}}
		}),
		mut(func(p *Profile) { p.Limits.MemoryMB = -1 }), mut(func(p *Profile) { p.Limits.ServiceMemoryMB = -1 }),
		mut(func(p *Profile) { p.Limits.PIDs = -1 }), mut(func(p *Profile) { p.Limits.CPUs = math.NaN() }),
		mut(func(p *Profile) { p.Limits.CPUs = math.Inf(1) }),
		mut(func(p *Profile) { p.Dependencies.HostPorts = []int{0} }),
		mut(func(p *Profile) { p.Dependencies.ExternalTCP = []string{"1.2.3.4:5432"} }),
		mut(func(p *Profile) { p.Dependencies.Services = []ServiceSpec{{Name: "", Image: "postgres:16"}} }),
		mut(func(p *Profile) { p.SecretNames = []string{"K=V"} }), mut(func(p *Profile) { p.SecretNames = []string{"1BAD"} }),
		mut(func(p *Profile) { p.GitPolicy.SSHHostAlias = "-oProxyCommand=evil" }),
	}
	for i, p := range bad {
		if _, err := st.Create(p); !errors.Is(err, ErrInvalidProfile) {
			t.Errorf("case %d: err = %v; want ErrInvalidProfile", i, err)
		}
	}

	for _, pair := range [][2]string{{"alpha", rootA}, {"beta", rootB}, {"gamma", rootC}, {"delta", rootD}} {
		if _, err := st.Create(sampleProfile(pair[0], pair[1])); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.RemoveAll(rootA)
	_ = os.RemoveAll(rootB)
	_ = os.Symlink(rootC, rootB)
	recs, err := st.List()
	// Sorted by ID: alpha (missing -> broken), beta (symlink -> broken), delta (healthy), gamma (overlaps beta -> broken).
	if err != nil || len(recs) != 4 || !recs[0].Broken || recs[0].BrokenReason == "" || !recs[1].Broken || recs[1].BrokenReason == "" || recs[2].Broken || !recs[3].Broken {
		t.Fatalf("broken/overlap check failed: recs=%+v err=%v", recs, err)
	}
	if rec, err := st.Get("alpha"); err != nil || !rec.Broken || rec.BrokenReason == "" {
		t.Fatalf("get broken = (%+v, %v)", rec, err)
	}
	// Symlink profile file and ID mismatch and corrupt JSON must all fail closed with empty Record{}.
	_ = os.WriteFile(filepath.Join(dataDir, "clients/mismatch.json"), []byte(`{"id":"other"}`), 0o600)
	if rec, err := st.Get("mismatch"); err == nil || rec.Broken {
		t.Fatalf("mismatch get = (%+v, %v); want empty Record + err", rec, err)
	}
	_ = os.Remove(filepath.Join(dataDir, "clients/mismatch.json"))
	_ = os.WriteFile(filepath.Join(dataDir, "clients/corrupt.json"), []byte("{bad"), 0o600)
	if rec, err := st.Get("corrupt"); err == nil || rec.Broken || !strings.Contains(err.Error(), "corrupt.json") {
		t.Fatalf("corrupt get = (%+v, %v)", rec, err)
	}
	if _, err := st.List(); err == nil || !strings.Contains(err.Error(), "corrupt.json") {
		t.Fatalf("corrupt list = %v", err)
	}
	_ = os.Remove(filepath.Join(dataDir, "clients/corrupt.json"))
	// Empty/relative root in another saved profile must NOT alias process CWD (".") and break healthy siblings.
	_ = os.WriteFile(filepath.Join(dataDir, "clients/empty-root.json"), []byte(`{"id":"empty-root","name":"Empty","root":""}`), 0o600)
	if rec, err := st.Get("delta"); err != nil || rec.Broken {
		t.Fatalf("healthy client delta falsely broken by empty-root sibling: (%+v, %v)", rec, err)
	}
	_ = os.Remove(filepath.Join(dataDir, "clients/empty-root.json"))
	// Invalid filename ID (UPPER.json) must fail closed on List().
	_ = os.WriteFile(filepath.Join(dataDir, "clients/UPPER.json"), []byte(`{"id":"UPPER","name":"Bad","root":"/tmp"}`), 0o600)
	if _, err := st.List(); !errors.Is(err, ErrInvalidProfile) {
		t.Fatalf("UPPER.json list err = %v; want ErrInvalidProfile", err)
	}
	_ = os.Remove(filepath.Join(dataDir, "clients/UPPER.json"))
	_ = os.Symlink(filepath.Join(dataDir, "clients/gamma.json"), filepath.Join(dataDir, "clients/symprof.json"))
	if rec, err := st.Get("symprof"); err == nil || rec.Broken {
		t.Fatalf("symlink profile get = (%+v, %v); want error", rec, err)
	}
}

func TestStoreConcurrentAccess(t *testing.T) {
	base, _, _, st := setupTestStore(t)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			id := "worker-" + strconv.Itoa(n)
			root := mkDir(t, filepath.Join(base, "conc", id))
			p, err := st.Create(sampleProfile(id, root))
			if err != nil {
				t.Errorf("create %s: %v", id, err)
				return
			}
			p.Name = "Updated " + id
			if _, err := st.Update(id, p); err != nil {
				t.Errorf("update %s: %v", id, err)
			}
			if _, err := st.Get(id); err != nil {
				t.Errorf("get %s: %v", id, err)
			}
			if _, err := st.List(); err != nil {
				t.Errorf("list: %v", err)
			}
			if err := st.Delete(id); err != nil {
				t.Errorf("delete %s: %v", id, err)
			}
		}(i)
	}
	wg.Wait()
}
