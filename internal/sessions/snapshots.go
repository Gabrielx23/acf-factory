package sessions

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/audit"
	"github.com/Gabrielx23/acf-factory/internal/clients"
	_ "modernc.org/sqlite"
)

const (
	DefaultSnapshotMaxFileBytes int64 = 10 << 20 // 10 MiB
	snapshotsDirName                  = "snapshots"
)

var (
	ErrSnapshotNotFound = errors.New("snapshot not found")
	ErrSnapshotOverlap  = errors.New("snapshot store must not overlap client root")
	ErrSnapshotLocked   = errors.New("cannot restore snapshot while a writing session holds the folder lock")

	defaultSnapshotExcludes = []string{
		"node_modules", ".git", "dist", "build", "target",
		".next", ".nuxt", "__pycache__", ".venv", "vendor",
		".gradle", ".cache",
	}
)

const snapshotsSchemaSQL = `
CREATE TABLE IF NOT EXISTS snapshots (
	id            TEXT PRIMARY KEY,
	client_id     TEXT NOT NULL,
	project_path  TEXT NOT NULL,
	session_id    TEXT NOT NULL DEFAULT '',
	kind          TEXT NOT NULL,
	fingerprint   TEXT NOT NULL,
	file_count    INTEGER NOT NULL,
	total_bytes   INTEGER NOT NULL,
	skipped_json  TEXT NOT NULL DEFAULT '[]',
	manifest_json TEXT NOT NULL DEFAULT '{}',
	created_at    TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_snapshots_client_project
	ON snapshots (client_id, project_path, created_at DESC);
`

type SkippedFile struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
	Size   int64  `json:"size,omitempty"`
}

type SnapshotFileMeta struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
	Mode   uint32 `json:"mode"`
}

type Snapshot struct {
	ID          string                      `json:"id"`
	ClientID    string                      `json:"client_id"`
	ProjectPath string                      `json:"project_path"`
	SessionID   string                      `json:"session_id,omitempty"`
	Kind        string                      `json:"kind"`
	Fingerprint string                      `json:"fingerprint"`
	FileCount   int                         `json:"file_count"`
	TotalBytes  int64                       `json:"total_bytes"`
	Skipped     []SkippedFile               `json:"skipped,omitempty"`
	Manifest    map[string]SnapshotFileMeta `json:"-"`
	CreatedAt   time.Time                   `json:"created_at"`
}

type SnapshotDiffEntry struct {
	Path           string `json:"path"`
	Status         string `json:"status"` // added | modified | deleted
	UnifiedDiff    string `json:"unified_diff,omitempty"`
	OutsideSession bool   `json:"outside_session,omitempty"`
	BinaryOrLarge  bool   `json:"binary_or_large,omitempty"`
}

type SnapshotDiff struct {
	FromID  string              `json:"from_id"`
	ToID    string              `json:"to_id"`
	Entries []SnapshotDiffEntry `json:"entries"`
	Text    string              `json:"text"`
}

type SnapshotRequest struct {
	ClientID    string
	ProjectPath string
	SessionID   string
	Kind        string // start | done | manual
}

// SnapshotManager captures, diffs, fingerprints, and restores plain-folder snapshots
// privately in <dataDir>/snapshots/ (never inside the project folder, S-25).
type SnapshotManager struct {
	dataDir string
	rootDir string
	clients *clients.Store
	audit   *audit.Store
	db      *sql.DB
	now     func() time.Time
}

func IsGitRepo(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	_, err := os.Lstat(filepath.Join(filepath.Clean(dir), ".git"))
	return err == nil
}

func NewSnapshotManager(dataDir string, clientStore *clients.Store, auditStore *audit.Store) (*SnapshotManager, error) {
	if strings.TrimSpace(dataDir) == "" || clientStore == nil {
		return nil, fmt.Errorf("%w: dataDir and clientStore are required", ErrInvalidRequest)
	}
	absData, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	snapRoot := filepath.Join(filepath.Clean(absData), snapshotsDirName)
	if err := errors.Join(os.MkdirAll(snapRoot, 0o700), os.Chmod(snapRoot, 0o700)); err != nil {
		return nil, fmt.Errorf("create snapshots dir: %w", err)
	}
	realData, err := filepath.EvalSymlinks(filepath.Clean(absData))
	if err != nil {
		return nil, fmt.Errorf("canonicalize data dir: %w", err)
	}
	realSnapRoot, err := filepath.EvalSymlinks(snapRoot)
	if err != nil {
		return nil, fmt.Errorf("canonicalize snapshots dir: %w", err)
	}
	dbPath := filepath.Join(filepath.Clean(absData), audit.DBFileName)
	if err := ensurePrivateFile(dbPath); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{"PRAGMA busy_timeout=5000;", "PRAGMA journal_mode=WAL;", "PRAGMA synchronous=NORMAL;"} {
		if _, err := db.Exec(pragma); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if _, err := db.Exec(snapshotsSchemaSQL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrate snapshots schema: %w", err)
	}
	return &SnapshotManager{
		dataDir: realData,
		rootDir: realSnapRoot,
		clients: clientStore,
		audit:   auditStore,
		db:      db,
		now:     time.Now,
	}, nil
}

func (s *SnapshotManager) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func ensurePrivateFile(path string) error {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("path %q must be a regular file", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	_ = f.Close()
	return os.Chmod(path, 0o600)
}

func (s *SnapshotManager) verifyProjectTarget(clientID, projectPath string) (clients.Record, string, string, []string, int64, error) {
	rec, err := s.clients.Get(strings.TrimSpace(clientID))
	if err != nil {
		return clients.Record{}, "", "", nil, 0, err
	}
	if rec.Broken {
		return clients.Record{}, "", "", nil, 0, fmt.Errorf("%w: client %q: %s", ErrClientBroken, rec.Profile.ID, rec.BrokenReason)
	}
	canonRoot, hostDir, _, err := resolveWorkDir(rec.Profile.Root, projectPath)
	if err != nil {
		return clients.Record{}, "", "", nil, 0, err
	}
	if pathsOverlapStrict(s.dataDir, canonRoot) || pathsOverlapStrict(s.rootDir, canonRoot) {
		return clients.Record{}, "", "", nil, 0, ErrSnapshotOverlap
	}
	rel, err := filepath.Rel(canonRoot, hostDir)
	if err != nil {
		return clients.Record{}, "", "", nil, 0, err
	}
	normRel := filepath.ToSlash(filepath.Clean(rel))
	excludes := slices.Clone(defaultSnapshotExcludes)
	maxBytes := DefaultSnapshotMaxFileBytes
	for _, pr := range rec.Profile.Projects {
		if filepath.ToSlash(filepath.Clean(pr.Path)) == normRel {
			excludes = append(excludes, pr.SnapshotExcludes...)
			if pr.SnapshotMaxFileBytes > 0 {
				maxBytes = pr.SnapshotMaxFileBytes
			}
			break
		}
	}
	return rec, normRel, hostDir, excludes, maxBytes, nil
}

func (s *SnapshotManager) snapshotDir(clientID, projectRel, snapID string) string {
	h := sha256.Sum256([]byte(projectRel))
	return filepath.Join(s.rootDir, clientID, hex.EncodeToString(h[:8]), snapID)
}

func (s *SnapshotManager) CaptureSnapshot(ctx context.Context, req SnapshotRequest) (Snapshot, error) {
	kind := cmp.Or(strings.TrimSpace(req.Kind), "manual")
	if kind != "start" && kind != "done" && kind != "manual" {
		return Snapshot{}, fmt.Errorf("%w: invalid snapshot kind %q", ErrInvalidRequest, kind)
	}
	rec, normRel, hostDir, excludes, maxBytes, err := s.verifyProjectTarget(req.ClientID, req.ProjectPath)
	if err != nil {
		return Snapshot{}, err
	}
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	snapID := fmt.Sprintf("snap-%d-%s", s.now().UTC().UnixNano(), hex.EncodeToString(rnd[:]))
	dstRoot := s.snapshotDir(rec.Profile.ID, normRel, snapID)
	if err := os.MkdirAll(dstRoot, 0o700); err != nil {
		return Snapshot{}, err
	}
	manifest, skipped, totalBytes, err := walkProjectFiles(hostDir, excludes, maxBytes, func(rel string, srcPath string, info fs.FileInfo) error {
		dst := filepath.Join(dstRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return err
		}
		return copyFile(srcPath, dst, info.Mode().Perm())
	})
	if err != nil {
		_ = os.RemoveAll(dstRoot)
		return Snapshot{}, err
	}
	fp := computeManifestFingerprint(manifest)
	snap := Snapshot{
		ID: snapID, ClientID: rec.Profile.ID, ProjectPath: normRel,
		SessionID: strings.TrimSpace(req.SessionID), Kind: kind,
		Fingerprint: fp, FileCount: len(manifest), TotalBytes: totalBytes,
		Skipped: skipped, Manifest: manifest, CreatedAt: s.now().UTC(),
	}
	if skipped == nil {
		skipped = []SkippedFile{}
	}
	skipJSON, _ := json.Marshal(skipped)
	manJSON, _ := json.Marshal(manifest)
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO snapshots (id, client_id, project_path, session_id, kind, fingerprint, file_count, total_bytes, skipped_json, manifest_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		snap.ID, snap.ClientID, snap.ProjectPath, snap.SessionID, snap.Kind,
		snap.Fingerprint, snap.FileCount, snap.TotalBytes, string(skipJSON), string(manJSON),
		snap.CreatedAt.Format(time.RFC3339Nano),
	); err != nil {
		_ = os.RemoveAll(dstRoot)
		return Snapshot{}, err
	}
	return snap, nil
}

func (s *SnapshotManager) CurrentFingerprint(clientID, projectPath string) (string, []SkippedFile, error) {
	_, _, hostDir, excludes, maxBytes, err := s.verifyProjectTarget(clientID, projectPath)
	if err != nil {
		return "", nil, err
	}
	manifest, skipped, _, err := walkProjectFiles(hostDir, excludes, maxBytes, nil)
	if err != nil {
		return "", nil, err
	}
	return computeManifestFingerprint(manifest), skipped, nil
}

func (s *SnapshotManager) ListSnapshots(ctx context.Context, clientID, projectPath string) ([]Snapshot, error) {
	normRel := ""
	if strings.TrimSpace(projectPath) != "" {
		normRel = filepath.ToSlash(filepath.Clean(projectPath))
	}
	query := `SELECT id, client_id, project_path, session_id, kind, fingerprint, file_count, total_bytes, skipped_json, manifest_json, created_at FROM snapshots WHERE client_id = ?`
	args := []any{strings.TrimSpace(clientID)}
	if normRel != "" {
		query += ` AND project_path = ?`
		args = append(args, normRel)
	}
	query += ` ORDER BY created_at DESC, id DESC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Snapshot{}
	for rows.Next() {
		sn, err := scanSnapshot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sn)
	}
	return out, rows.Err()
}

func (s *SnapshotManager) GetSnapshot(ctx context.Context, id string) (Snapshot, error) {
	row := s.db.QueryRowContext(ctx, `SELECT id, client_id, project_path, session_id, kind, fingerprint, file_count, total_bytes, skipped_json, manifest_json, created_at FROM snapshots WHERE id = ?`, strings.TrimSpace(id))
	sn, err := scanSnapshot(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Snapshot{}, fmt.Errorf("%w: %s", ErrSnapshotNotFound, id)
	}
	return sn, err
}

func (s *SnapshotManager) DiffSnapshots(ctx context.Context, fromID, toID string) (SnapshotDiff, error) {
	fromSnap, err := s.GetSnapshot(ctx, fromID)
	if err != nil {
		return SnapshotDiff{}, err
	}
	toSnap, err := s.GetSnapshot(ctx, toID)
	if err != nil {
		return SnapshotDiff{}, err
	}
	if fromSnap.ClientID != toSnap.ClientID || fromSnap.ProjectPath != toSnap.ProjectPath {
		return SnapshotDiff{}, fmt.Errorf("%w: snapshots belong to different projects", ErrInvalidRequest)
	}
	fromDir := s.snapshotDir(fromSnap.ClientID, fromSnap.ProjectPath, fromSnap.ID)
	toDir := s.snapshotDir(toSnap.ClientID, toSnap.ProjectPath, toSnap.ID)

	paths := make(map[string]bool, len(fromSnap.Manifest)+len(toSnap.Manifest))
	for p := range fromSnap.Manifest {
		paths[p] = true
	}
	for p := range toSnap.Manifest {
		paths[p] = true
	}
	sorted := make([]string, 0, len(paths))
	for p := range paths {
		sorted = append(sorted, p)
	}
	sort.Strings(sorted)

	var entries []SnapshotDiffEntry
	var buf strings.Builder
	for _, p := range sorted {
		fm, inFrom := fromSnap.Manifest[p]
		tm, inTo := toSnap.Manifest[p]
		if inFrom && inTo && fm.SHA256 == tm.SHA256 {
			continue
		}
		var entry SnapshotDiffEntry
		entry.Path = p
		switch {
		case !inFrom && inTo:
			entry.Status = "added"
			entry.UnifiedDiff, entry.BinaryOrLarge = buildSimpleUnifiedDiff(p, "", filepath.Join(toDir, filepath.FromSlash(p)))
		case inFrom && !inTo:
			entry.Status = "deleted"
			entry.UnifiedDiff, entry.BinaryOrLarge = buildSimpleUnifiedDiff(p, filepath.Join(fromDir, filepath.FromSlash(p)), "")
		default:
			entry.Status = "modified"
			entry.UnifiedDiff, entry.BinaryOrLarge = buildSimpleUnifiedDiff(p, filepath.Join(fromDir, filepath.FromSlash(p)), filepath.Join(toDir, filepath.FromSlash(p)))
		}
		if toSnap.SessionID == "" && fromSnap.SessionID != "" {
			entry.OutsideSession = true
		}
		entries = append(entries, entry)
		buf.WriteString(entry.UnifiedDiff)
	}
	return SnapshotDiff{FromID: fromSnap.ID, ToID: toSnap.ID, Entries: entries, Text: buf.String()}, nil
}

func (s *SnapshotManager) RestoreSnapshot(ctx context.Context, snapID string, lockCheck func(hostWorkDir string) bool) (Snapshot, error) {
	snap, err := s.GetSnapshot(ctx, snapID)
	if err != nil {
		return Snapshot{}, err
	}
	_, _, hostDir, excludes, maxBytes, err := s.verifyProjectTarget(snap.ClientID, snap.ProjectPath)
	if err != nil {
		return Snapshot{}, err
	}
	if lockCheck != nil && lockCheck(hostDir) {
		return Snapshot{}, ErrSnapshotLocked
	}
	srcRoot := s.snapshotDir(snap.ClientID, snap.ProjectPath, snap.ID)
	curManifest, _, _, err := walkProjectFiles(hostDir, excludes, maxBytes, nil)
	if err != nil {
		return Snapshot{}, err
	}
	// Helper to ensure target and its parent directory do not escape hostDir via symlinks.
	verifyRestoreTarget := func(rel string) (string, error) {
		if strings.TrimSpace(rel) == "" || filepath.IsAbs(rel) || slices.Contains(strings.Split(filepath.ToSlash(rel), "/"), "..") {
			return "", fmt.Errorf("%w: invalid snapshot entry path %q", ErrInvalidRequest, rel)
		}
		target := filepath.Join(hostDir, filepath.FromSlash(rel))
		parent := filepath.Dir(target)
		// Walk upward until an existing directory is found and ensure it resolves inside hostDir.
		cur := parent
		for {
			if _, lErr := os.Lstat(cur); lErr == nil {
				resolvedParent, rErr := filepath.EvalSymlinks(cur)
				if rErr != nil || !pathsWithinDir(hostDir, resolvedParent) {
					return "", fmt.Errorf("%w: restore target parent escapes project folder: %q", ErrSnapshotOverlap, rel)
				}
				break
			}
			next := filepath.Dir(cur)
			if next == cur {
				break
			}
			cur = next
		}
		if fi, lErr := os.Lstat(target); lErr == nil && fi.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: refusing to overwrite or remove symlink %q", ErrSnapshotOverlap, rel)
		}
		return target, nil
	}
	// Remove files added after snapshot.
	var removed, restored int
	for rel := range curManifest {
		if _, keep := snap.Manifest[rel]; !keep {
			target, vErr := verifyRestoreTarget(rel)
			if vErr != nil {
				return Snapshot{}, vErr
			}
			if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
				return Snapshot{}, fmt.Errorf("remove added file %q: %w", rel, err)
			}
			removed++
		}
	}
	// Restore files from snapshot atomically.
	for rel, meta := range snap.Manifest {
		src := filepath.Join(srcRoot, filepath.FromSlash(rel))
		dst, vErr := verifyRestoreTarget(rel)
		if vErr != nil {
			return Snapshot{}, vErr
		}
		if cur, ok := curManifest[rel]; ok && cur.SHA256 == meta.SHA256 {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return Snapshot{}, err
		}
		if err := copyFileAtomic(src, dst, fs.FileMode(meta.Mode).Perm()); err != nil {
			return Snapshot{}, err
		}
		restored++
	}
	if s.audit != nil {
		_, _ = s.audit.Append(ctx, audit.Event{
			Kind:      audit.KindSnapshotRestore,
			ClientID:  snap.ClientID,
			SessionID: snap.SessionID,
			Actor:     "user",
			Summary:   fmt.Sprintf("restored snapshot %s on %s (%d restored, %d removed)", snap.ID, snap.ProjectPath, restored, removed),
			Details: map[string]any{
				"snapshot_id":  snap.ID,
				"project_path": snap.ProjectPath,
				"restored":     restored,
				"removed":      removed,
			},
		})
	}
	return snap, nil
}

func scanSnapshot(scanner interface{ Scan(dest ...any) error }) (Snapshot, error) {
	var (
		sn                         Snapshot
		skipJSON, manJSON, created string
	)
	if err := scanner.Scan(&sn.ID, &sn.ClientID, &sn.ProjectPath, &sn.SessionID, &sn.Kind,
		&sn.Fingerprint, &sn.FileCount, &sn.TotalBytes, &skipJSON, &manJSON, &created); err != nil {
		return Snapshot{}, err
	}
	_ = json.Unmarshal([]byte(skipJSON), &sn.Skipped)
	_ = json.Unmarshal([]byte(manJSON), &sn.Manifest)
	if t, err := time.Parse(time.RFC3339Nano, created); err == nil {
		sn.CreatedAt = t
	}
	return sn, nil
}

func walkProjectFiles(root string, excludes []string, maxBytes int64, visit func(rel, srcPath string, info fs.FileInfo) error) (map[string]SnapshotFileMeta, []SkippedFile, int64, error) {
	manifest := make(map[string]SnapshotFileMeta)
	var skipped []SkippedFile
	var totalBytes int64
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if p == root {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if isExcluded(relSlash, d.Name(), excludes) {
			skipped = append(skipped, SkippedFile{Path: relSlash, Reason: "excluded"})
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			skipped = append(skipped, SkippedFile{Path: relSlash, Reason: "symlink"})
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			skipped = append(skipped, SkippedFile{Path: relSlash, Reason: "non-regular"})
			return nil
		}
		if maxBytes > 0 && info.Size() > maxBytes {
			skipped = append(skipped, SkippedFile{Path: relSlash, Reason: "exceeds size limit", Size: info.Size()})
			return nil
		}
		hash, err := fileSHA256(p)
		if err != nil {
			return err
		}
		if visit != nil {
			if err := visit(relSlash, p, info); err != nil {
				return err
			}
		}
		manifest[relSlash] = SnapshotFileMeta{SHA256: hash, Size: info.Size(), Mode: uint32(info.Mode().Perm())}
		totalBytes += info.Size()
		return nil
	})
	return manifest, skipped, totalBytes, err
}

func isExcluded(relSlash, base string, excludes []string) bool {
	for _, pat := range excludes {
		clean := strings.Trim(filepath.ToSlash(strings.TrimSpace(pat)), "/")
		if clean == "" {
			continue
		}
		if base == clean || relSlash == clean || strings.HasPrefix(relSlash, clean+"/") {
			return true
		}
		if matched, _ := filepath.Match(clean, base); matched {
			return true
		}
		if matched, _ := filepath.Match(clean, relSlash); matched {
			return true
		}
	}
	return false
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func copyFileAtomic(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".acf-restore-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_, cErr := io.Copy(tmp, in)
	if err := errors.Join(cErr, tmp.Chmod(perm), tmp.Sync(), tmp.Close()); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func copyFile(src, dst string, perm fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	_, cErr := io.Copy(out, in)
	return errors.Join(cErr, out.Close())
}

func computeManifestFingerprint(m map[string]SnapshotFileMeta) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		fmt.Fprintf(h, "%s:%s:%d\n", k, m[k].SHA256, m[k].Size)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func buildSimpleUnifiedDiff(relPath, fromPath, toPath string) (string, bool) {
	var oldBytes, newBytes []byte
	if fromPath != "" {
		b, err := os.ReadFile(fromPath)
		if err != nil || len(b) > 256<<10 || slices.Contains(b, 0) {
			return fmt.Sprintf("--- a/%s\n+++ b/%s\n[binary or large file omitted]\n", relPath, relPath), true
		}
		oldBytes = b
	}
	if toPath != "" {
		b, err := os.ReadFile(toPath)
		if err != nil || len(b) > 256<<10 || slices.Contains(b, 0) {
			return fmt.Sprintf("--- a/%s\n+++ b/%s\n[binary or large file omitted]\n", relPath, relPath), true
		}
		newBytes = b
	}
	oldLines := splitLines(string(oldBytes))
	newLines := splitLines(string(newBytes))
	var b strings.Builder
	fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n@@ -1,%d +1,%d @@\n", relPath, relPath, len(oldLines), len(newLines))
	for _, l := range oldLines {
		b.WriteByte('-')
		b.WriteString(l)
		b.WriteByte('\n')
	}
	for _, l := range newLines {
		b.WriteByte('+')
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return b.String(), false
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.TrimSuffix(s, "\n")
	return strings.Split(s, "\n")
}

func pathsOverlapStrict(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	sep := string(filepath.Separator)
	return ca == cb || strings.HasPrefix(ca, cb+sep) || strings.HasPrefix(cb, ca+sep)
}

func pathsWithinDir(base, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(base), filepath.Clean(target))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
