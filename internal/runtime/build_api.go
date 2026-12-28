package runtime

import (
	"archive/tar"
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

func newSocketHTTPClient(socketPath string, timeout time.Duration) (*http.Client, error) {
	netw, addr, _, err := parseEngineEndpoint(socketPath)
	if err != nil {
		return nil, err
	}
	tr := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, netw, addr)
		},
	}
	return &http.Client{Transport: tr, Timeout: timeout}, nil
}

// ImageExistsAPI checks whether an image tag exists via Docker Engine HTTP API.
func ImageExistsAPI(ctx context.Context, httpClient *http.Client, tag string) (bool, error) {
	if httpClient == nil {
		return false, errors.New("image inspect requires non-nil http client")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/images/"+url.PathEscape(tag)+"/json", nil)
	if err != nil {
		return false, err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return false, fmt.Errorf("%w: GET /images/%s/json: %w", ErrEngineUnavailable, tag, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return true, nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	return false, fmt.Errorf("docker API GET /images/%s/json: HTTP %d", tag, resp.StatusCode)
}

// BuildImageAPI builds a container image via Docker Engine HTTP API POST /build
// streaming a tar archive of contextDir while rejecting escaping symlinks and respecting .dockerignore.
func BuildImageAPI(ctx context.Context, httpClient *http.Client, contextDir, dockerfileRel, tag, platform string, buildArgs map[string]string) (string, error) {
	if httpClient == nil {
		return "", errors.New("image build requires non-nil http client")
	}
	absCtx, err := filepath.Abs(contextDir)
	if err != nil {
		return "", err
	}
	realCtx, err := filepath.EvalSymlinks(absCtx)
	if err != nil {
		return "", fmt.Errorf("resolve build context %q: %w", contextDir, err)
	}
	dfRel := filepath.ToSlash(strings.TrimPrefix(cmp.Or(dockerfileRel, "Dockerfile"), "./"))
	if strings.HasPrefix(dfRel, "/") || strings.Contains(dfRel, "..") {
		return "", fmt.Errorf("invalid dockerfile relative path %q", dockerfileRel)
	}
	ignorePatterns := loadDockerignore(realCtx)

	pr, pw := io.Pipe()
	tarErrCh := make(chan error, 1)
	go func() {
		tarErrCh <- writeContextTar(pw, realCtx, dfRel, ignorePatterns)
	}()

	q := url.Values{}
	q.Set("t", tag)
	q.Set("dockerfile", dfRel)
	q.Set("rm", "true")
	q.Set("forcerm", "true")
	if strings.TrimSpace(platform) != "" {
		q.Set("platform", strings.TrimSpace(platform))
	}
	if len(buildArgs) > 0 {
		b, err := json.Marshal(buildArgs)
		if err != nil {
			_ = pr.Close()
			return "", err
		}
		q.Set("buildargs", string(b))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker/build?"+q.Encode(), pr)
	if err != nil {
		_ = pr.Close()
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-tar")

	buildClient := &http.Client{Transport: httpClient.Transport}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		buildClient.Timeout = 10 * time.Minute
	}
	resp, err := buildClient.Do(req)
	if err != nil {
		_ = pr.CloseWithError(err)
		return "", fmt.Errorf("%w: POST /build: %w", ErrEngineUnavailable, err)
	}
	defer resp.Body.Close()

	var logBuf strings.Builder
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		logBuf.Write(raw)
		if tErr := <-tarErrCh; tErr != nil {
			return logBuf.String(), fmt.Errorf("docker build tar error: %w", tErr)
		}
		var msg struct{ Message string }
		_ = json.Unmarshal(raw, &msg)
		return logBuf.String(), fmt.Errorf("docker API POST /build: HTTP %d (%s)", resp.StatusCode, cmp.Or(strings.TrimSpace(msg.Message), strings.TrimSpace(string(raw))))
	}

	dec := json.NewDecoder(resp.Body)
	var buildErr error
	for {
		var ev struct {
			Stream      string `json:"stream"`
			Error       string `json:"error"`
			ErrorDetail struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if err := dec.Decode(&ev); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			buildErr = fmt.Errorf("read build stream: %w", err)
			break
		}
		if ev.Stream != "" {
			logBuf.WriteString(ev.Stream)
		}
		if msg := cmp.Or(strings.TrimSpace(ev.ErrorDetail.Message), strings.TrimSpace(ev.Error)); msg != "" {
			logBuf.WriteString(msg + "\n")
			buildErr = errors.New(msg)
			break
		}
	}
	tarErr := <-tarErrCh
	return logBuf.String(), cmp.Or(buildErr, tarErr)
}

func loadDockerignore(ctxDir string) []string {
	f, err := os.Open(filepath.Join(ctxDir, ".dockerignore"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var patterns []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(filepath.ToSlash(line), "./")
		line = strings.TrimPrefix(line, "/")
		line = strings.TrimSuffix(line, "/")
		if line != "" {
			patterns = append(patterns, line)
		}
	}
	return patterns
}

func isIgnoredPath(rel string, patterns []string) bool {
	if rel == "." || rel == "" {
		return false
	}
	for _, pat := range patterns {
		if strings.HasPrefix(pat, "!") {
			continue
		}
		if rel == pat || strings.HasPrefix(rel, pat+"/") {
			return true
		}
		if matched, err := path.Match(pat, rel); err == nil && matched {
			return true
		}
		if matched, err := path.Match(pat, path.Base(rel)); err == nil && matched {
			return true
		}
	}
	return false
}

func writeContextTar(pw *io.PipeWriter, realCtx, dockerfileRel string, ignores []string) error {
	tw := tar.NewWriter(pw)
	walkErr := filepath.WalkDir(realCtx, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relFS, err := filepath.Rel(realCtx, p)
		if err != nil {
			return err
		}
		if relFS == "." {
			return nil
		}
		rel := filepath.ToSlash(relFS)
		if rel != dockerfileRel && rel != ".dockerignore" && isIgnoredPath(rel, ignores) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		var link string
		if info.Mode()&os.ModeSymlink != 0 {
			link, err = os.Readlink(p)
			if err != nil {
				return err
			}
			resolved, rerr := filepath.EvalSymlinks(p)
			if rerr != nil || !isSubpath(realCtx, resolved) {
				return fmt.Errorf("build context symlink %q escapes context root", rel)
			}
		}
		if !info.Mode().IsRegular() && !info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			return nil
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = rel
		if d.IsDir() {
			hdr.Name += "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	closeErr := tw.Close()
	err := cmp.Or(walkErr, closeErr)
	_ = pw.CloseWithError(err)
	return err
}
