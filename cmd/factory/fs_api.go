package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"time"
)

var errFolderPickerUnavailable = errors.New("native folder picker unavailable; enter the absolute path manually")

var folderPickerPrompts = map[string]string{
	"":          "Select Client Root Folder",
	"root":      "Select Client Root Folder",
	"gh-config": "Select GitHub CLI Config Folder",
}

type subfolderEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Kind string `json:"kind"`
}

func defaultPickFolder(ctx context.Context, prompt string) (string, bool, error) {
	switch goruntime.GOOS {
	case "darwin":
		script := fmt.Sprintf("POSIX path of (choose folder with prompt %q)", prompt)
		cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", script)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			errText := stderr.String() + " " + err.Error()
			if strings.Contains(errText, "User canceled") || strings.Contains(errText, "(-128)") {
				return "", true, nil
			}
			return "", false, fmt.Errorf("folder picker failed: %w", err)
		}
		raw := strings.TrimSpace(stdout.String())
		if raw == "" {
			return "", true, nil
		}
		if raw != "/" {
			raw = strings.TrimRight(raw, "/")
		}
		if resolved, err := filepath.EvalSymlinks(raw); err == nil {
			raw = resolved
		}
		return filepath.Clean(raw), false, nil

	case "linux":
		if zenity, err := exec.LookPath("zenity"); err == nil {
			cmd := exec.CommandContext(ctx, zenity, "--file-selection", "--directory", "--title="+prompt)
			var stdout bytes.Buffer
			cmd.Stdout = &stdout
			if err := cmd.Run(); err != nil {
				var exitErr *exec.ExitError
				if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
					return "", true, nil
				}
				return "", false, fmt.Errorf("folder picker failed: %w", err)
			}
			raw := strings.TrimSpace(stdout.String())
			if raw == "" {
				return "", true, nil
			}
			if resolved, err := filepath.EvalSymlinks(raw); err == nil {
				raw = resolved
			}
			return filepath.Clean(raw), false, nil
		}
		if kdialog, err := exec.LookPath("kdialog"); err == nil {
			cmd := exec.CommandContext(ctx, kdialog, "--getexistingdirectory")
			var stdout bytes.Buffer
			cmd.Stdout = &stdout
			if err := cmd.Run(); err != nil {
				var exitErr *exec.ExitError
				if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
					return "", true, nil
				}
				return "", false, fmt.Errorf("folder picker failed: %w", err)
			}
			raw := strings.TrimSpace(stdout.String())
			if raw == "" {
				return "", true, nil
			}
			if resolved, err := filepath.EvalSymlinks(raw); err == nil {
				raw = resolved
			}
			return filepath.Clean(raw), false, nil
		}
		return "", false, errFolderPickerUnavailable

	default:
		return "", false, errFolderPickerUnavailable
	}
}

func registerFSRoutes(mux *http.ServeMux, deps FactoryDeps) {
	mux.HandleFunc("POST /api/fs/pick-folder", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Purpose string `json:"purpose,omitempty"`
		}
		if r.Body != nil {
			if err := decodeJSONBody(r, &req); err != nil && !errors.Is(err, io.EOF) {
				writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
		}
		prompt, ok := folderPickerPrompts[strings.TrimSpace(req.Purpose)]
		if !ok {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "invalid folder picker purpose"})
			return
		}
		picker := deps.PickFolder
		if picker == nil {
			picker = defaultPickFolder
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		selected, cancelled, err := picker(ctx, prompt)
		if err != nil {
			if errors.Is(err, errFolderPickerUnavailable) {
				writeJSONResponse(w, http.StatusNotImplemented, map[string]string{"error": err.Error()})
				return
			}
			writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if cancelled {
			writeJSONResponse(w, http.StatusOK, map[string]any{"cancelled": true})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"path": selected, "cancelled": false})
	})

	mux.HandleFunc("POST /api/fs/subfolders", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Root string `json:"root"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		clean, err := validateScanRoot(req.Root, deps.DataDir)
		if err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		rootKind := detectDirProjectKind(clean)
		entries, err := os.ReadDir(clean)
		if err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": fmt.Sprintf("read root folder: %v", err)})
			return
		}
		subfolders := make([]subfolderEntry, 0, len(entries))
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, ".") || e.Type()&os.ModeSymlink != 0 || !e.IsDir() {
				continue
			}
			childPath := filepath.Join(clean, name)
			subfolders = append(subfolders, subfolderEntry{
				Name: name,
				Path: name,
				Kind: detectDirProjectKind(childPath),
			})
		}
		slices.SortFunc(subfolders, func(a, b subfolderEntry) int {
			return strings.Compare(a.Name, b.Name)
		})
		writeJSONResponse(w, http.StatusOK, map[string]any{
			"root":       clean,
			"root_kind":  rootKind,
			"subfolders": subfolders,
		})
	})
}

func detectDirProjectKind(dir string) string {
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
		return "git"
	}
	return "plain-folder"
}

func validateScanRoot(raw, dataDir string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !filepath.IsAbs(trimmed) || fsHasDotDot(trimmed) {
		return "", errors.New("root must be a clean absolute path")
	}
	clean := filepath.Clean(trimmed)
	if clean == string(filepath.Separator) || fsHasSSHSegment(clean) {
		return "", errors.New("forbidden root folder")
	}
	fi, err := os.Lstat(clean)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return "", errors.New("root must be an existing non-symlink directory")
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil || resolved != clean {
		return "", errors.New("root traverses a symlink")
	}
	if _, err := os.Lstat(filepath.Join(clean, ".ssh")); err == nil || !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("root cannot contain .ssh")
	}
	if entries, err := os.ReadDir(clean); err == nil {
		for _, e := range entries {
			if strings.EqualFold(e.Name(), ".ssh") {
				return "", errors.New("root cannot contain .ssh")
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		homeClean := filepath.Clean(home)
		if fsSameOrParent(clean, homeClean) {
			return "", errors.New("root cannot be or surround the user home directory")
		}
		if homeReal, rErr := filepath.EvalSymlinks(homeClean); rErr == nil && fsSameOrParent(clean, homeReal) {
			return "", errors.New("root cannot be or surround the user home directory")
		}
	}
	if strings.TrimSpace(dataDir) != "" {
		if dataAbs, err := filepath.Abs(dataDir); err == nil {
			dataClean := filepath.Clean(dataAbs)
			if fsPathsOverlap(clean, dataClean) {
				return "", errors.New("root cannot overlap factory data directory")
			}
			if dataReal, rErr := filepath.EvalSymlinks(dataClean); rErr == nil && fsPathsOverlap(clean, dataReal) {
				return "", errors.New("root cannot overlap factory data directory")
			}
		}
	}
	return clean, nil
}

func fsHasDotDot(p string) bool {
	return slices.Contains(strings.Split(filepath.ToSlash(p), "/"), "..")
}

func fsHasSSHSegment(p string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if strings.EqualFold(seg, ".ssh") {
			return true
		}
	}
	return false
}

func fsFoldPath(p string) string {
	c := filepath.Clean(p)
	if goruntime.GOOS == "darwin" {
		return strings.ToLower(c)
	}
	return c
}

func fsSameOrParent(candidate, target string) bool {
	a, b := fsFoldPath(candidate), fsFoldPath(target)
	sep := string(filepath.Separator)
	return a == b || strings.HasPrefix(b, a+sep) || (a == sep && b != sep)
}

func fsPathsOverlap(a, b string) bool {
	return fsSameOrParent(a, b) || fsSameOrParent(b, a)
}
