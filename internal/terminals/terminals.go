package terminals

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	DefaultScrollbackLines = 10000
	defaultMaxViewerBytes  = 1 << 20
	authCookieName         = "acf_factory_token"
	opCont                 = 0x0
	opText                 = 0x1
	opBinary               = 0x2
	opClose                = 0x8
	opPing                 = 0x9
	opPong                 = 0xA
)

var (
	ErrNilRuntime             = errors.New("terminal runtime is nil")
	ErrInvalidSession         = errors.New("invalid session or container id")
	ErrSessionAlreadyAttached = errors.New("session already attached")
	ErrSessionNotFound        = errors.New("terminal session not found")
	errWS                     = errors.New("websocket error")
)

type Runtime interface {
	AttachContainerTTY(ctx context.Context, containerID string) (io.ReadWriteCloser, error)
	ResizeContainerTTY(ctx context.Context, containerID string, cols, rows int) error
}

type Options struct {
	ScrollbackLines  int
	MaxBatchBytes    int
	MaxInputBytes    int
	MaxViewerBytes   int
	ThrottleInterval time.Duration
	Logf             func(format string, args ...any)
}

type HandlerConfig struct{ BoundAddr, Token, AllowedOrigin string }

type Manager struct {
	rt       Runtime
	opts     Options
	mu       sync.Mutex
	sessions map[string]*sessionStream
}

func posOr[T ~int | ~int64](v, def T) T {
	if v <= 0 {
		return def
	}
	return v
}

func NewManager(rt Runtime, opts Options) *Manager {
	opts.ScrollbackLines = posOr(opts.ScrollbackLines, DefaultScrollbackLines)
	opts.ThrottleInterval = posOr(opts.ThrottleInterval, 16*time.Millisecond)
	opts.MaxBatchBytes = posOr(opts.MaxBatchBytes, 32*1024)
	opts.MaxInputBytes = posOr(opts.MaxInputBytes, 1<<20)
	opts.MaxViewerBytes = posOr(opts.MaxViewerBytes, defaultMaxViewerBytes)
	return &Manager{rt: rt, opts: opts, sessions: make(map[string]*sessionStream)}
}

func (m *Manager) logf(format string, args ...any) {
	if m.opts.Logf != nil {
		m.opts.Logf(format, args...)
	}
}

func (m *Manager) get(id string) *sessionStream {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessions[id]
}

func (m *Manager) Attach(ctx context.Context, sessionID, containerID string) error {
	if m.rt == nil {
		return ErrNilRuntime
	}
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(containerID) == "" {
		return ErrInvalidSession
	}
	if m.get(sessionID) != nil {
		return ErrSessionAlreadyAttached
	}
	tty, err := m.rt.AttachContainerTTY(ctx, containerID)
	if err != nil {
		m.logf("terminals: attach failed session=%s container=%s err=%v", sessionID, containerID, err)
		return err
	}
	m.logf("terminals: attached session=%s container=%s", sessionID, containerID)
	s := &sessionStream{
		mgr:         m,
		sessionID:   sessionID,
		containerID: containerID,
		tty:         tty,
		scrollback:  NewRingBuffer(m.opts.ScrollbackLines),
	}
	m.mu.Lock()
	if _, exists := m.sessions[sessionID]; exists {
		m.mu.Unlock()
		_ = tty.Close()
		return ErrSessionAlreadyAttached
	}
	m.sessions[sessionID] = s
	m.mu.Unlock()

	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := s.tty.Read(buf)
			if n > 0 {
				s.mu.Lock()
				if !s.closed {
					s.scrollback.Write(buf[:n])
					s.pending = append(s.pending, buf[:n]...)
					if elapsed := time.Since(s.lastFlush); len(s.pending) >= s.mgr.opts.MaxBatchBytes || elapsed >= s.mgr.opts.ThrottleInterval {
						s.flushLocked()
					} else if s.flushTimer == nil {
						s.flushTimer = time.AfterFunc(s.mgr.opts.ThrottleInterval-elapsed, func() {
							s.mu.Lock()
							defer s.mu.Unlock()
							if !s.closed && len(s.pending) > 0 {
								s.flushLocked()
							}
						})
					}
				}
				s.mu.Unlock()
			}
			if err != nil {
				m.logf("terminals: tty read ended session=%s container=%s err=%v", sessionID, containerID, err)
				s.finishOnEOF()
				m.mu.Lock()
				if m.sessions[sessionID] == s {
					delete(m.sessions, sessionID)
				}
				m.mu.Unlock()
				return
			}
		}
	}()
	return nil
}

func (m *Manager) Detach(sessionID string) error {
	m.mu.Lock()
	s, ok := m.sessions[sessionID]
	delete(m.sessions, sessionID)
	m.mu.Unlock()
	if !ok {
		return ErrSessionNotFound
	}
	s.close()
	return nil
}

func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, s := range m.sessions {
		delete(m.sessions, id)
		s.close()
	}
	return nil
}

func (m *Manager) Scrollback(sessionID string) ([]byte, error) {
	if s := m.get(sessionID); s != nil {
		return s.scrollback.Bytes(), nil
	}
	return nil, ErrSessionNotFound
}

func (m *Manager) Handler(cfg HandlerConfig) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		wantOrigin := cmp.Or(cfg.AllowedOrigin, "http://"+cfg.BoundAddr)
		if cfg.BoundAddr == "" || r.Host != cfg.BoundAddr || !slices.Equal(r.Header.Values("Origin"), []string{wantOrigin}) {
			m.logf("terminals: ws 403 forbidden path=%s host=%q wantHost=%q origins=%q wantOrigin=%q", r.URL.Path, r.Host, cfg.BoundAddr, r.Header.Values("Origin"), wantOrigin)
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		got := ""
		auths := r.Header.Values("Authorization")
		_, cookieErr := r.Cookie(authCookieName)
		hasCookie := cookieErr == nil
		if len(auths) == 1 {
			if s, tok, ok := strings.Cut(auths[0], " "); ok && strings.EqualFold(s, "Bearer") {
				got = tok
			}
		} else if c, err := r.Cookie(authCookieName); len(auths) == 0 && err == nil {
			got = c.Value
		}
		if cfg.Token == "" || len(got) == 0 || subtle.ConstantTimeCompare([]byte(got), []byte(cfg.Token)) != 1 {
			m.logf("terminals: ws 401 unauthorized path=%s authHeaders=%d hasCookie=%t", r.URL.Path, len(auths), hasCookie)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		rest, ok1 := strings.CutPrefix(r.URL.Path, "/api/terminals/")
		sid, ok2 := strings.CutSuffix(rest, "/ws")
		s := m.get(sid)
		if r.Method != http.MethodGet || !ok1 || !ok2 || sid == "" || strings.Contains(sid, "/") || s == nil {
			m.logf("terminals: ws 404 session not found method=%s path=%s sid=%q attached=%t", r.Method, r.URL.Path, sid, s != nil)
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
		if key == "" || !strings.Contains(strings.ToLower(strings.Join(r.Header.Values("Connection"), ",")), "upgrade") || !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") || strings.TrimSpace(r.Header.Get("Sec-WebSocket-Version")) != "13" {
			m.logf("terminals: ws 400 bad websocket upgrade path=%s hasKey=%t upgrade=%q connection=%q version=%q", r.URL.Path, key != "", r.Header.Get("Upgrade"), strings.Join(r.Header.Values("Connection"), ","), r.Header.Get("Sec-WebSocket-Version"))
			http.Error(w, "bad websocket upgrade", http.StatusBadRequest)
			return
		}
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			m.logf("terminals: ws 500 hijack failed path=%s err=%v", r.URL.Path, err)
			http.Error(w, "hijack failed", http.StatusInternalServerError)
			return
		}
		ws := newWSConn(conn, rw.Reader, m.opts.MaxInputBytes, m.opts.MaxViewerBytes)
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			m.logf("terminals: ws 404 stream closed session=%s", sid)
			_, _ = conn.Write([]byte("HTTP/1.1 404 Not Found\r\nConnection: close\r\nContent-Length: 0\r\n\r\n"))
			_ = conn.Close()
			return
		}
		if len(s.pending) > 0 {
			s.flushLocked()
		}
		s.viewers = append(s.viewers, ws)
		viewerCount := len(s.viewers)
		snap := s.scrollback.Bytes()
		s.mu.Unlock()

		defer func() {
			s.mu.Lock()
			if idx := slices.Index(s.viewers, ws); idx >= 0 {
				s.viewers = slices.Delete(s.viewers, idx, idx+1)
			}
			s.mu.Unlock()
			ws.closeQueue()
			_ = conn.SetWriteDeadline(time.Now().Add(50 * time.Millisecond))
			_ = ws.writeFrame(opClose, nil)
			_ = conn.Close()
		}()

		sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		if _, err := conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + base64.StdEncoding.EncodeToString(sum[:]) + "\r\n\r\n")); err != nil {
			m.logf("terminals: ws 101 write failed session=%s err=%v", sid, err)
			return
		}
		m.logf("terminals: ws 101 connected session=%s viewers=%d scrollback=%d", sid, viewerCount, len(snap))
		ws.startWriter(snap, m.opts.MaxBatchBytes)

		var loopErr error
		for {
			op, payload, err := ws.readMessage()
			if err != nil {
				loopErr = err
				break
			}
			var msg struct {
				Type, Data string
				Cols, Rows int
			}
			if op == opText && json.Unmarshal(payload, &msg) == nil {
				if msg.Type == "focus" {
					s.mu.Lock()
					if idx := slices.Index(s.viewers, ws); idx >= 0 {
						s.viewers = append(slices.Delete(s.viewers, idx, idx+1), ws)
					}
					s.mu.Unlock()
				} else if msg.Type == "resize" && s.isActive(ws) && msg.Cols > 0 && msg.Rows > 0 && msg.Cols <= 1000 && msg.Rows <= 1000 {
					ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
					if rErr := m.rt.ResizeContainerTTY(ctx, s.containerID, msg.Cols, msg.Rows); rErr != nil {
						m.logf("terminals: resize failed session=%s cols=%d rows=%d: %v", sid, msg.Cols, msg.Rows, rErr)
					}
					cancel()
				} else if msg.Type == "input" && len(msg.Data) > 0 && s.isActive(ws) {
					s.writeTTY([]byte(msg.Data))
				}
			} else if op == opBinary && len(payload) > 0 && s.isActive(ws) {
				s.writeTTY(payload)
			}
		}
		m.logf("terminals: ws closed session=%s err=%v", sid, loopErr)
	})
}

type sessionStream struct {
	mgr         *Manager
	sessionID   string
	containerID string
	tty         io.ReadWriteCloser
	ttyWriteMu  sync.Mutex
	scrollback  *RingBuffer
	mu          sync.Mutex
	viewers     []*wsConn
	pending     []byte
	lastFlush   time.Time
	flushTimer  *time.Timer
	closed      bool
}

func (s *sessionStream) writeTTY(p []byte) {
	s.ttyWriteMu.Lock()
	defer s.ttyWriteMu.Unlock()
	_, _ = s.tty.Write(p)
}

func (s *sessionStream) flushLocked() {
	if s.flushTimer != nil {
		s.flushTimer.Stop()
		s.flushTimer = nil
	}
	if len(s.pending) == 0 {
		return
	}
	data := s.pending
	s.pending, s.lastFlush = nil, time.Now()
	var alive []*wsConn
	for _, v := range s.viewers {
		if v.enqueue(data) {
			alive = append(alive, v)
		} else {
			v.closeQueueAndConn()
		}
	}
	s.viewers = alive
}

func (s *sessionStream) isActive(v *wsConn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.viewers) > 0 && s.viewers[len(s.viewers)-1] == v
}

func (s *sessionStream) finishOnEOF() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if len(s.pending) > 0 {
		s.flushLocked()
	}
	s.closed = true
	if s.flushTimer != nil {
		s.flushTimer.Stop()
		s.flushTimer = nil
	}
	viewers := s.viewers
	s.viewers = nil
	s.mu.Unlock()
	for _, v := range viewers {
		v.closeQueueAndConn()
	}
	_ = s.tty.Close()
}

func (s *sessionStream) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.flushTimer != nil {
		s.flushTimer.Stop()
		s.flushTimer = nil
	}
	viewers := s.viewers
	s.viewers = nil
	s.mu.Unlock()
	for _, v := range viewers {
		v.closeQueueAndConn()
	}
	_ = s.tty.Close()
}

type RingBuffer struct {
	mu                 sync.Mutex
	lines              [][]byte
	head, count, limit int
	partial            []byte
}

func NewRingBuffer(maxLines int) *RingBuffer {
	limit := posOr(maxLines, DefaultScrollbackLines)
	return &RingBuffer{lines: make([][]byte, limit), limit: limit}
}

func (r *RingBuffer) Write(p []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.partial = append(r.partial, p...)
	for idx := bytes.IndexByte(r.partial, '\n'); idx >= 0 || len(r.partial) > 64*1024; idx = bytes.IndexByte(r.partial, '\n') {
		if idx < 0 || idx >= 64*1024 {
			idx = 64*1024 - 1
		}
		r.lines[(r.head+r.count)%r.limit], r.partial = append([]byte(nil), r.partial[:idx+1]...), r.partial[idx+1:]
		r.head = (r.head + (r.count / r.limit)) % r.limit
		r.count = min(r.count+1, r.limit)
	}
	if len(r.partial) == 0 {
		r.partial = nil
	}
}

func (r *RingBuffer) Bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []byte
	for i := range r.count {
		out = append(out, r.lines[(r.head+i)%r.limit]...)
	}
	return append(out, r.partial...)
}

func (r *RingBuffer) LineCount() int { r.mu.Lock(); defer r.mu.Unlock(); return r.count }

type wsConn struct {
	conn      net.Conn
	br        *bufio.Reader
	maxRead   int
	maxBuf    int
	bufMu     sync.Mutex
	buf       []byte
	bufClosed bool
	notify    chan struct{}
	writeMu   sync.Mutex
	closed    bool
}

func newWSConn(conn net.Conn, br *bufio.Reader, maxRead, maxBuf int) *wsConn {
	return &wsConn{
		conn:    conn,
		br:      br,
		maxRead: maxRead,
		maxBuf:  posOr(maxBuf, defaultMaxViewerBytes),
		notify:  make(chan struct{}, 1),
	}
}

// enqueue appends bytes to the viewer's coalescing buffer without blocking.
// Returns false if the viewer is closed or exceeds the buffer cap (backpressure disconnect).
func (c *wsConn) enqueue(data []byte) bool {
	c.bufMu.Lock()
	if c.bufClosed || len(c.buf)+len(data) > c.maxBuf {
		c.bufClosed = true
		c.buf = nil
		c.bufMu.Unlock()
		return false
	}
	c.buf = append(c.buf, data...)
	c.bufMu.Unlock()
	select {
	case c.notify <- struct{}{}:
	default:
	}
	return true
}

func (c *wsConn) closeQueue() {
	c.bufMu.Lock()
	c.bufClosed = true
	c.bufMu.Unlock()
	select {
	case c.notify <- struct{}{}:
	default:
	}
}

func (c *wsConn) closeQueueAndConn() {
	c.closeQueue()
	c.writeMu.Lock()
	c.closed = true
	c.writeMu.Unlock()
	_ = c.conn.Close()
}

func (c *wsConn) startWriter(initial []byte, chunkSize int) {
	step := posOr(chunkSize, 32*1024)
	go func() {
		for off := 0; off < len(initial); off += step {
			end := min(off+step, len(initial))
			if c.writeFrame(opBinary, initial[off:end]) != nil {
				c.closeQueueAndConn()
				return
			}
		}
		for {
			c.bufMu.Lock()
			if len(c.buf) > 0 {
				chunk := c.buf
				c.buf = nil
				c.bufMu.Unlock()
				if c.writeFrame(opBinary, chunk) != nil {
					c.closeQueueAndConn()
					return
				}
				continue
			}
			closed := c.bufClosed
			c.bufMu.Unlock()
			if closed {
				return
			}
			<-c.notify
		}
	}()
}

func (c *wsConn) readMessage() (byte, []byte, error) {
	msgOp, msg := byte(0), []byte(nil)
	read := func(b []byte) bool { _, err := io.ReadFull(c.br, b); return err == nil }
	for {
		var hdr [8]byte
		if !read(hdr[:2]) || hdr[1]&0x80 == 0 || hdr[0]&0x70 != 0 {
			return 0, nil, errWS
		}
		fin, op, n := hdr[0]&0x80 != 0, hdr[0]&0x0F, uint64(hdr[1]&0x7F)
		if (op >= 0x8 && (!fin || n > 125)) || (n == 126 && !read(hdr[:2])) || (n == 127 && !read(hdr[:8])) {
			return 0, nil, errWS
		}
		if n == 126 {
			n = uint64(binary.BigEndian.Uint16(hdr[:2]))
		} else if n == 127 {
			n = binary.BigEndian.Uint64(hdr[:8])
		}
		if n > uint64(c.maxRead) || !read(hdr[:4]) {
			return 0, nil, errWS
		}
		payload := make([]byte, int(n))
		if !read(payload) {
			return 0, nil, errWS
		}
		for i := range payload {
			payload[i] ^= hdr[i%4]
		}
		if op == opPing {
			_ = c.writeFrame(opPong, payload)
		} else if op == opClose {
			_ = c.writeFrame(opClose, nil)
			return opClose, nil, io.EOF
		} else if op == opText || op == opBinary {
			if msgOp != 0 {
				return 0, nil, errWS
			}
			msgOp, msg = op, payload
		} else if op == opCont && msgOp != 0 && len(msg)+len(payload) <= c.maxRead {
			msg = append(msg, payload...)
		} else if op != opPong {
			return 0, nil, errWS
		}
		if (op == opText || op == opBinary || op == opCont) && fin {
			return msgOp, msg, nil
		}
	}
}

func (c *wsConn) writeFrame(op byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed {
		return io.ErrClosedPipe
	}
	if op == opClose {
		c.closed = true
	}
	hdr := []byte{0x80 | op, byte(len(payload))}
	if n := len(payload); n >= 126 && n <= 65535 {
		hdr = binary.BigEndian.AppendUint16([]byte{0x80 | op, 126}, uint16(n))
	} else if n > 65535 {
		hdr = binary.BigEndian.AppendUint64([]byte{0x80 | op, 127}, uint64(n))
	}
	if _, err := c.conn.Write(hdr); err != nil || len(payload) == 0 {
		return err
	}
	_, err := c.conn.Write(payload)
	return err
}
