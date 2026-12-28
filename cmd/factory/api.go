package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/acf"
	"github.com/Gabrielx23/acf-factory/internal/audit"
	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/egress"
	"github.com/Gabrielx23/acf-factory/internal/gitbroker"
	"github.com/Gabrielx23/acf-factory/internal/runtime"
	"github.com/Gabrielx23/acf-factory/internal/sessions"
	"github.com/Gabrielx23/acf-factory/internal/terminals"
)

// FactoryDeps groups the backend services wired into the HTTP API.
type FactoryDeps struct {
	BoundAddr       string
	AuthToken       string
	DataDir         string
	DiscoverEngine  func(context.Context) (runtime.EngineInfo, error)
	PickFolder      func(ctx context.Context, prompt string) (string, bool, error)
	AuditStore      *audit.Store
	ClientStore     *clients.Store
	SecretStore     clients.SecretStore
	SessionManager  *sessions.Manager
	TerminalManager *terminals.Manager
	Broker          *gitbroker.Broker
	BlockedEvents   func(context.Context) ([]egress.BlockedEvent, error)
	ACFService      *acf.Service
	SnapshotManager *sessions.SnapshotManager
	Logf            func(format string, args ...any)
}

type engineDefaults struct {
	MemoryMB              int     `json:"memory_mb"`
	ServiceMemoryMB       int     `json:"service_memory_mb"`
	CPUs                  float64 `json:"cpus"`
	PIDs                  int     `json:"pids"`
	MaxConcurrentSessions int     `json:"max_concurrent_sessions"`
}

func defaultEngineCaps() engineDefaults {
	return engineDefaults{
		MemoryMB:              clients.DefaultMemoryMB,
		ServiceMemoryMB:       clients.DefaultServiceMemoryMB,
		CPUs:                  clients.DefaultCPUs,
		PIDs:                  clients.DefaultPIDs,
		MaxConcurrentSessions: sessions.DefaultMaxConcurrentSessions,
	}
}

func writeJSONResponse(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func decodeJSONBody(r *http.Request, dst any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("unexpected trailing JSON content")
	}
	return nil
}

func registerAPIRoutes(mux *http.ServeMux, deps FactoryDeps) {
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":"ok"}`+"\n")
	})

	mux.HandleFunc("GET /api/engine", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if deps.DiscoverEngine == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]any{
				"status":   "unavailable",
				"error":    "engine discovery unavailable",
				"defaults": defaultEngineCaps(),
			})
			return
		}
		if info, err := deps.DiscoverEngine(ctx); err == nil {
			writeJSONResponse(w, http.StatusOK, map[string]any{
				"status":   "available",
				"engine":   info,
				"defaults": defaultEngineCaps(),
			})
		} else {
			status := "unavailable"
			if errors.Is(err, runtime.ErrUnsupportedEngine) || errors.Is(err, runtime.ErrUnsupportedPlatform) {
				status = "refused"
			}
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]any{
				"status":   status,
				"error":    err.Error(),
				"defaults": defaultEngineCaps(),
			})
		}
	})

	registerClientRoutes(mux, deps)
	registerFSRoutes(mux, deps)
	registerSessionRoutes(mux, deps)
	registerTerminalRoutes(mux, deps)
	registerBrokerRoutes(mux, deps)
	registerAuditRoutes(mux, deps)
	registerACFRoutes(mux, deps)

	mux.HandleFunc("GET /api/egress/blocked", func(w http.ResponseWriter, r *http.Request) {
		if deps.BlockedEvents == nil {
			writeJSONResponse(w, http.StatusOK, map[string]any{"events": []egress.BlockedEvent{}})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		events, err := deps.BlockedEvents(ctx)
		if err != nil {
			writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if events == nil {
			events = []egress.BlockedEvent{}
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"events": events})
	})
}

func registerClientRoutes(mux *http.ServeMux, deps FactoryDeps) {
	mux.HandleFunc("GET /api/clients", func(w http.ResponseWriter, _ *http.Request) {
		if deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "client store unavailable"})
			return
		}
		recs, err := deps.ClientStore.List()
		if err != nil {
			writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if recs == nil {
			recs = []clients.Record{}
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"clients": recs})
	})

	mux.HandleFunc("POST /api/clients", func(w http.ResponseWriter, r *http.Request) {
		if deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "client store unavailable"})
			return
		}
		var profile clients.Profile
		if err := decodeJSONBody(r, &profile); err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		created, err := deps.ClientStore.Create(profile)
		if err != nil {
			status := http.StatusInternalServerError
			switch {
			case errors.Is(err, clients.ErrInvalidProfile):
				status = http.StatusBadRequest
			case errors.Is(err, clients.ErrClientExists):
				status = http.StatusConflict
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusCreated, map[string]any{"client": created})
	})

	mux.HandleFunc("GET /api/clients/{id}", func(w http.ResponseWriter, r *http.Request) {
		if deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "client store unavailable"})
			return
		}
		rec, err := deps.ClientStore.Get(r.PathValue("id"))
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, clients.ErrClientNotFound) || errors.Is(err, clients.ErrInvalidProfile) {
				status = http.StatusNotFound
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"client": rec})
	})

	mux.HandleFunc("PUT /api/clients/{id}", func(w http.ResponseWriter, r *http.Request) {
		if deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "client store unavailable"})
			return
		}
		var profile clients.Profile
		if err := decodeJSONBody(r, &profile); err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		updated, err := deps.ClientStore.Update(r.PathValue("id"), profile)
		if err != nil {
			status := http.StatusInternalServerError
			switch {
			case errors.Is(err, clients.ErrClientNotFound):
				status = http.StatusNotFound
			case errors.Is(err, clients.ErrInvalidProfile), errors.Is(err, clients.ErrImmutableID):
				status = http.StatusBadRequest
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"client": updated})
	})

	mux.HandleFunc("DELETE /api/clients/{id}", func(w http.ResponseWriter, r *http.Request) {
		if deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "client store unavailable"})
			return
		}
		if err := deps.ClientStore.Delete(r.PathValue("id")); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, clients.ErrClientNotFound) || errors.Is(err, clients.ErrInvalidProfile) {
				status = http.StatusNotFound
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]string{"status": "deleted"})
	})

	mux.HandleFunc("POST /api/clients/{id}/login", func(w http.ResponseWriter, r *http.Request) {
		if deps.SessionManager == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "session manager unavailable"})
			return
		}
		var req struct {
			Harness       clients.Harness `json:"harness"`
			ConfirmShared bool            `json:"confirm_shared"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		res, err := deps.SessionManager.StartLoginSession(ctx, r.PathValue("id"), req.Harness, req.ConfirmShared)
		if err != nil {
			if deps.Logf != nil {
				deps.Logf("sessions: login start failed client=%s harness=%s err=%v", r.PathValue("id"), req.Harness, err)
			}
			if errors.Is(err, sessions.ErrSharedLoginVolume) {
				writeJSONResponse(w, http.StatusConflict, map[string]any{
					"error":          err.Error(),
					"shared_warning": res.SharedWarning,
				})
				return
			}
			status := http.StatusInternalServerError
			switch {
			case errors.Is(err, clients.ErrClientNotFound):
				status = http.StatusNotFound
			case errors.Is(err, sessions.ErrInvalidRequest), errors.Is(err, sessions.ErrClientBroken), errors.Is(err, clients.ErrInvalidProfile):
				status = http.StatusBadRequest
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		if deps.Logf != nil {
			deps.Logf("sessions: login started session=%s client=%s ticket=%s", res.Session.ID, res.Session.ClientID, res.Session.TicketID)
		}
		writeJSONResponse(w, http.StatusCreated, res)
	})

	mux.HandleFunc("POST /api/clients/{id}/worktrees", func(w http.ResponseWriter, r *http.Request) {
		if deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "client store unavailable"})
			return
		}
		var req struct {
			RepoPath string `json:"repo_path"`
			TicketID string `json:"ticket_id"`
			Branch   string `json:"branch"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		rec, err := deps.ClientStore.Get(r.PathValue("id"))
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, clients.ErrClientNotFound) || errors.Is(err, clients.ErrInvalidProfile) {
				status = http.StatusNotFound
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		if rec.Broken {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "client profile is broken: " + rec.BrokenReason})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		wt, err := sessions.CreateWorktree(ctx, rec.Profile.Root, req.RepoPath, req.TicketID, req.Branch)
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, sessions.ErrInvalidRequest) {
				status = http.StatusBadRequest
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusCreated, map[string]any{"worktree": wt})
	})

	mux.HandleFunc("GET /api/clients/{id}/secrets", func(w http.ResponseWriter, r *http.Request) {
		if deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "client store unavailable"})
			return
		}
		rec, err := deps.ClientStore.Get(r.PathValue("id"))
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, clients.ErrClientNotFound) || errors.Is(err, clients.ErrInvalidProfile) {
				status = http.StatusNotFound
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		names := slices.Clone(rec.Profile.SecretNames)
		if deps.SecretStore != nil {
			if stored, sErr := deps.SecretStore.ListNames(r.Context(), rec.Profile.ID); sErr == nil {
				for _, n := range stored {
					if !slices.Contains(names, n) {
						names = append(names, n)
					}
				}
			}
		}
		slices.Sort(names)
		if names == nil {
			names = []string{}
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"names": names})
	})

	mux.HandleFunc("POST /api/clients/{id}/secrets", func(w http.ResponseWriter, r *http.Request) {
		if deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "client store unavailable"})
			return
		}
		if deps.SecretStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "OS secret store unavailable"})
			return
		}
		var req struct {
			Name  string `json:"name"`
			Value string `json:"value"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		rec, err := deps.ClientStore.Get(r.PathValue("id"))
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, clients.ErrClientNotFound) || errors.Is(err, clients.ErrInvalidProfile) {
				status = http.StatusNotFound
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		if err := deps.SecretStore.Set(r.Context(), rec.Profile.ID, req.Name, req.Value); err != nil {
			status := http.StatusInternalServerError
			switch {
			case errors.Is(err, clients.ErrInvalidSecret):
				status = http.StatusBadRequest
			case errors.Is(err, clients.ErrSecretServiceUnavailable):
				status = http.StatusServiceUnavailable
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		if !slices.Contains(rec.Profile.SecretNames, req.Name) {
			prof := rec.Profile
			prof.SecretNames = append(slices.Clone(prof.SecretNames), req.Name)
			slices.Sort(prof.SecretNames)
			if _, uErr := deps.ClientStore.Update(prof.ID, prof); uErr != nil {
				writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": uErr.Error()})
				return
			}
		}
		writeJSONResponse(w, http.StatusCreated, map[string]string{"name": req.Name})
	})

	mux.HandleFunc("DELETE /api/clients/{id}/secrets/{name}", func(w http.ResponseWriter, r *http.Request) {
		if deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "client store unavailable"})
			return
		}
		rec, err := deps.ClientStore.Get(r.PathValue("id"))
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, clients.ErrClientNotFound) || errors.Is(err, clients.ErrInvalidProfile) {
				status = http.StatusNotFound
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		name := r.PathValue("name")
		if deps.SecretStore != nil {
			if err := deps.SecretStore.Delete(r.Context(), rec.Profile.ID, name); err != nil && !errors.Is(err, clients.ErrSecretNotFound) {
				status := http.StatusInternalServerError
				switch {
				case errors.Is(err, clients.ErrInvalidSecret):
					status = http.StatusBadRequest
				case errors.Is(err, clients.ErrSecretServiceUnavailable):
					status = http.StatusServiceUnavailable
				}
				writeJSONResponse(w, status, map[string]string{"error": err.Error()})
				return
			}
		}
		prof := rec.Profile
		prof.SecretNames = slices.DeleteFunc(slices.Clone(prof.SecretNames), func(n string) bool { return n == name })
		if _, err := deps.ClientStore.Update(prof.ID, prof); err != nil {
			writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]string{"status": "deleted"})
	})
}

func makeSessionView(s sessions.Session, store *clients.Store) map[string]any {
	b, _ := json.Marshal(s)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	if store != nil {
		if rec, err := store.Get(s.ClientID); err == nil {
			out["client_name"] = rec.Profile.Name
			out["client_color"] = rec.Profile.Color
		}
	}
	return out
}

func registerSessionRoutes(mux *http.ServeMux, deps FactoryDeps) {
	mux.HandleFunc("GET /api/sessions", func(w http.ResponseWriter, _ *http.Request) {
		if deps.SessionManager == nil {
			writeJSONResponse(w, http.StatusOK, map[string]any{"sessions": []any{}})
			return
		}
		list := deps.SessionManager.List()
		out := make([]map[string]any, 0, len(list))
		for _, s := range list {
			out = append(out, makeSessionView(s, deps.ClientStore))
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"sessions": out})
	})

	mux.HandleFunc("POST /api/sessions", func(w http.ResponseWriter, r *http.Request) {
		if deps.SessionManager == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "session manager unavailable"})
			return
		}
		var req struct {
			ClientID     string          `json:"client_id"`
			Harness      clients.Harness `json:"harness"`
			TicketID     string          `json:"ticket_id"`
			TicketBranch string          `json:"ticket_branch"`
			WorkDir      string          `json:"work_dir"`
			Image        string          `json:"image"`
			ReadOnly     bool            `json:"read_only"`
			StartCompose bool            `json:"start_compose"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		sess, err := deps.SessionManager.Start(ctx, sessions.StartRequest{
			ClientID:     req.ClientID,
			Harness:      req.Harness,
			TicketID:     req.TicketID,
			TicketBranch: req.TicketBranch,
			WorkDir:      req.WorkDir,
			Image:        req.Image,
			ReadOnly:     req.ReadOnly,
			StartCompose: req.StartCompose,
			Tty:          true,
			OpenStdin:    true,
		})
		if err != nil {
			if deps.Logf != nil {
				deps.Logf("sessions: start failed client=%s harness=%s ticket=%s err=%v", req.ClientID, req.Harness, req.TicketID, err)
			}
			status := http.StatusInternalServerError
			switch {
			case errors.Is(err, clients.ErrClientNotFound):
				status = http.StatusNotFound
			case errors.Is(err, sessions.ErrInvalidRequest), errors.Is(err, sessions.ErrClientBroken), errors.Is(err, clients.ErrInvalidProfile):
				status = http.StatusBadRequest
			case errors.Is(err, sessions.ErrWriteLockHeld), errors.Is(err, sessions.ErrMaxSessionsReached), errors.Is(err, sessions.ErrInsufficientMemory):
				status = http.StatusConflict
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		if deps.Logf != nil {
			deps.Logf("sessions: started session=%s client=%s ticket=%s", sess.ID, sess.ClientID, sess.TicketID)
		}
		writeJSONResponse(w, http.StatusCreated, map[string]any{"session": makeSessionView(sess, deps.ClientStore)})
	})

	mux.HandleFunc("POST /api/sessions/{id}/stop", func(w http.ResponseWriter, r *http.Request) {
		if deps.SessionManager == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "session manager unavailable"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		if err := deps.SessionManager.Stop(ctx, r.PathValue("id")); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, sessions.ErrSessionNotFound) {
				status = http.StatusNotFound
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]string{"status": "stopped"})
	})

	mux.HandleFunc("POST /api/sessions/{id}/restart", func(w http.ResponseWriter, r *http.Request) {
		if deps.SessionManager == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "session manager unavailable"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		sess, err := deps.SessionManager.RestartLost(ctx, r.PathValue("id"))
		if err != nil {
			status := http.StatusInternalServerError
			switch {
			case errors.Is(err, sessions.ErrSessionNotFound):
				status = http.StatusNotFound
			case errors.Is(err, sessions.ErrSessionNotLost), errors.Is(err, sessions.ErrWriteLockHeld), errors.Is(err, sessions.ErrMaxSessionsReached), errors.Is(err, sessions.ErrInsufficientMemory):
				status = http.StatusConflict
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusCreated, map[string]any{"session": makeSessionView(sess, deps.ClientStore)})
	})
}

func registerTerminalRoutes(mux *http.ServeMux, deps FactoryDeps) {
	mux.HandleFunc("GET /api/terminals/{id}/ws", func(w http.ResponseWriter, r *http.Request) {
		if deps.TerminalManager == nil {
			if deps.Logf != nil {
				deps.Logf("terminals: ws 503 manager unavailable path=%s", r.URL.Path)
			}
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "terminal manager unavailable"})
			return
		}
		deps.TerminalManager.Handler(terminals.HandlerConfig{
			BoundAddr: deps.BoundAddr,
			Token:     deps.AuthToken,
		}).ServeHTTP(w, r)
	})
}

func registerBrokerRoutes(mux *http.ServeMux, deps FactoryDeps) {
	mux.HandleFunc("GET /api/broker/pending", func(w http.ResponseWriter, _ *http.Request) {
		if deps.Broker == nil {
			writeJSONResponse(w, http.StatusOK, map[string]any{"requests": []gitbroker.WriteRequest{}})
			return
		}
		reqs := deps.Broker.PendingRequests()
		if reqs == nil {
			reqs = []gitbroker.WriteRequest{}
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"requests": reqs})
	})

	mux.HandleFunc("POST /api/broker/pending/{id}/approve", func(w http.ResponseWriter, r *http.Request) {
		if deps.Broker == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "git broker unavailable"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		resp, err := deps.Broker.Approve(ctx, r.PathValue("id"))
		if err != nil {
			status := http.StatusForbidden
			switch {
			case errors.Is(err, gitbroker.ErrWriteNotFound), errors.Is(err, gitbroker.ErrSessionNotFound):
				status = http.StatusNotFound
			case errors.Is(err, gitbroker.ErrBadRequest):
				status = http.StatusBadRequest
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, resp)
	})

	mux.HandleFunc("POST /api/broker/pending/{id}/deny", func(w http.ResponseWriter, r *http.Request) {
		if deps.Broker == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "git broker unavailable"})
			return
		}
		if err := deps.Broker.Deny(r.Context(), r.PathValue("id")); err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, gitbroker.ErrWriteNotFound) {
				status = http.StatusNotFound
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]string{"status": "denied"})
	})
}

func registerAuditRoutes(mux *http.ServeMux, deps FactoryDeps) {
	mux.HandleFunc("GET /api/audit", func(w http.ResponseWriter, r *http.Request) {
		if deps.AuditStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "audit store unavailable"})
			return
		}
		q := r.URL.Query()
		filter := audit.Filter{
			ClientID: q.Get("client_id"),
			Kind:     audit.EventKind(q.Get("kind")),
		}
		if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
			v, err := strconv.Atoi(rawLimit)
			if err != nil || v <= 0 {
				writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "invalid limit"})
				return
			}
			filter.Limit = v
		}
		if rawBefore := strings.TrimSpace(q.Get("before_id")); rawBefore != "" {
			v, err := strconv.ParseInt(rawBefore, 10, 64)
			if err != nil || v <= 0 {
				writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "invalid before_id"})
				return
			}
			filter.BeforeID = v
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		events, err := deps.AuditStore.Query(ctx, filter)
		if err != nil {
			writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if events == nil {
			events = []audit.Event{}
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"events": events})
	})
}
