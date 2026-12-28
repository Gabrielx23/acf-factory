package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Gabrielx23/acf-factory/internal/acf"
	"github.com/Gabrielx23/acf-factory/internal/clients"
	"github.com/Gabrielx23/acf-factory/internal/egress"
	"github.com/Gabrielx23/acf-factory/internal/gitbroker"
	"github.com/Gabrielx23/acf-factory/internal/sessions"
)

func verifyClientSession(deps FactoryDeps, clientID, sessionID string) (int, string) {
	if deps.SessionManager == nil || strings.TrimSpace(sessionID) == "" {
		return 0, ""
	}
	sess, err := deps.SessionManager.Get(strings.TrimSpace(sessionID))
	if err != nil {
		return http.StatusNotFound, "session not found"
	}
	if sess.ClientID != clientID {
		return http.StatusForbidden, "session does not belong to this client"
	}
	return 0, ""
}

func registerACFRoutes(mux *http.ServeMux, deps FactoryDeps) {
	mux.HandleFunc("GET /api/acf/status", func(w http.ResponseWriter, _ *http.Request) {
		writeJSONResponse(w, http.StatusOK, map[string]any{
			"pinned_version": acf.PinnedVersion(),
			"allowed_skills": acf.AllowedSkills,
		})
	})

	mux.HandleFunc("POST /api/acf/clients/{id}/install", func(w http.ResponseWriter, r *http.Request) {
		if deps.ACFService == nil || deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "acf service unavailable"})
			return
		}
		var req struct {
			RepoPath     string `json:"repo_path"`
			SessionID    string `json:"session_id"`
			Profile      string `json:"profile"`
			Upgrade      bool   `json:"upgrade"`
			RunConfigure bool   `json:"run_configure"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		rec, err := deps.ClientStore.Get(r.PathValue("id"))
		if err != nil {
			writeJSONResponse(w, mapClientErr(err), map[string]string{"error": err.Error()})
			return
		}
		if rec.Broken {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "client profile is broken: " + rec.BrokenReason})
			return
		}
		if code, msg := verifyClientSession(deps, rec.Profile.ID, req.SessionID); code != 0 {
			writeJSONResponse(w, code, map[string]string{"error": msg})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		res, err := deps.ACFService.InstallOrUpgrade(ctx, acf.InstallRequest{
			ClientID: rec.Profile.ID, ClientRoot: rec.Profile.Root, RepoRelPath: req.RepoPath,
			SessionID: req.SessionID, Profile: req.Profile, Upgrade: req.Upgrade, RunConfigure: req.RunConfigure,
		})
		if err != nil {
			status := http.StatusInternalServerError
			switch {
			case errors.Is(err, acf.ErrUpgradeRefused):
				status = http.StatusConflict
			case errors.Is(err, acf.ErrPathEscape):
				status = http.StatusForbidden
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, res)
	})

	mux.HandleFunc("GET /api/acf/clients/{id}/repo", func(w http.ResponseWriter, r *http.Request) {
		if deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "client store unavailable"})
			return
		}
		rec, err := deps.ClientStore.Get(r.PathValue("id"))
		if err != nil {
			writeJSONResponse(w, mapClientErr(err), map[string]string{"error": err.Error()})
			return
		}
		view, err := acf.ReadRepo(rec.Profile.Root, r.URL.Query().Get("repo_path"))
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, acf.ErrPathEscape) {
				status = http.StatusForbidden
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, view)
	})

	mux.HandleFunc("GET /api/acf/clients/{id}/fingerprint", func(w http.ResponseWriter, r *http.Request) {
		if deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "client store unavailable"})
			return
		}
		rec, err := deps.ClientStore.Get(r.PathValue("id"))
		if err != nil {
			writeJSONResponse(w, mapClientErr(err), map[string]string{"error": err.Error()})
			return
		}
		fp, err := acf.RepoFingerprint(rec.Profile.Root, r.URL.Query().Get("repo_path"))
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, acf.ErrPathEscape) {
				status = http.StatusForbidden
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]string{"fingerprint": fp})
	})

	mux.HandleFunc("POST /api/acf/clients/{id}/flip", func(w http.ResponseWriter, r *http.Request) {
		if deps.ACFService == nil || deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "acf service unavailable"})
			return
		}
		var req struct {
			RepoPath     string `json:"repo_path"`
			NotePath     string `json:"note_path"`
			Field        string `json:"field"`
			NewStatus    string `json:"new_status"`
			TermName     string `json:"term_name"`
			Approver     string `json:"approver"`
			ExpectedHash string `json:"expected_hash"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		rec, err := deps.ClientStore.Get(r.PathValue("id"))
		if err != nil {
			writeJSONResponse(w, mapClientErr(err), map[string]string{"error": err.Error()})
			return
		}
		if rec.Broken {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "client profile is broken: " + rec.BrokenReason})
			return
		}
		res, err := deps.ACFService.FlipStatus(r.Context(), acf.FlipRequest{
			ClientID: rec.Profile.ID, ClientRoot: rec.Profile.Root, RepoPath: req.RepoPath,
			NotePath: req.NotePath, Field: req.Field, NewStatus: req.NewStatus,
			TermName: req.TermName, Approver: req.Approver, ExpectedHash: req.ExpectedHash,
		})
		if err != nil {
			status := http.StatusForbidden
			if errors.Is(err, acf.ErrConflict) {
				writeJSONResponse(w, http.StatusConflict, map[string]any{"error": err.Error(), "conflict": true, "note": res.Note})
				return
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, res)
	})

	mux.HandleFunc("GET /api/acf/skills", func(w http.ResponseWriter, r *http.Request) {
		if deps.ACFService == nil {
			writeJSONResponse(w, http.StatusOK, map[string]any{"runs": []acf.SkillRun{}})
			return
		}
		runs, err := deps.ACFService.ListSkillRuns(r.Context(), r.URL.Query().Get("client_id"), r.URL.Query().Get("screen"))
		if err != nil {
			writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"runs": runs})
	})

	mux.HandleFunc("POST /api/acf/clients/{id}/skills/run", func(w http.ResponseWriter, r *http.Request) {
		if deps.ACFService == nil || deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "acf service unavailable"})
			return
		}
		var req struct {
			RepoPath   string          `json:"repo_path"`
			Skill      string          `json:"skill"`
			TargetPath string          `json:"target_path"`
			Screen     string          `json:"screen"`
			Harness    clients.Harness `json:"harness"`
			ReadOnly   bool            `json:"read_only"`
			PromptNote string          `json:"prompt_note"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		rec, err := deps.ClientStore.Get(r.PathValue("id"))
		if err != nil {
			writeJSONResponse(w, mapClientErr(err), map[string]string{"error": err.Error()})
			return
		}
		if rec.Broken {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "client profile is broken: " + rec.BrokenReason})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		run, err := deps.ACFService.RunSkill(ctx, acf.SkillRunRequest{
			ClientID: rec.Profile.ID, ClientRoot: rec.Profile.Root, RepoPath: req.RepoPath,
			Skill: req.Skill, TargetPath: req.TargetPath, Screen: req.Screen,
			Harness: req.Harness, ReadOnly: req.ReadOnly, PromptNote: req.PromptNote,
		})
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, acf.ErrDisallowedSkill) || errors.Is(err, acf.ErrPathEscape) {
				status = http.StatusForbidden
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusCreated, map[string]any{"run": run})
	})

	mux.HandleFunc("GET /api/acf/pipelines", func(w http.ResponseWriter, r *http.Request) {
		if deps.ACFService == nil {
			writeJSONResponse(w, http.StatusOK, map[string]any{"runs": []acf.PipelineRun{}})
			return
		}
		runs, err := deps.ACFService.ListPipelineRuns(r.Context(), r.URL.Query().Get("client_id"), r.URL.Query().Get("repo_path"))
		if err != nil {
			writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"runs": runs})
	})

	mux.HandleFunc("POST /api/acf/clients/{id}/pipelines/run", func(w http.ResponseWriter, r *http.Request) {
		if deps.ACFService == nil || deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "acf service unavailable"})
			return
		}
		var req struct {
			RepoPath  string `json:"repo_path"`
			RefID     string `json:"ref_id"`
			SessionID string `json:"session_id"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		rec, err := deps.ClientStore.Get(r.PathValue("id"))
		if err != nil {
			writeJSONResponse(w, mapClientErr(err), map[string]string{"error": err.Error()})
			return
		}
		if rec.Broken {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "client profile is broken: " + rec.BrokenReason})
			return
		}
		if code, msg := verifyClientSession(deps, rec.Profile.ID, req.SessionID); code != 0 {
			writeJSONResponse(w, code, map[string]string{"error": msg})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
		defer cancel()
		run, err := deps.ACFService.RunLocalPipeline(ctx, acf.PipelineRunRequest{
			ClientID: rec.Profile.ID, ClientRoot: rec.Profile.Root, RepoPath: req.RepoPath,
			RefID: req.RefID, SessionID: req.SessionID,
		})
		if err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusCreated, map[string]any{"run": run})
	})

	mux.HandleFunc("GET /api/acf/reviews", func(w http.ResponseWriter, r *http.Request) {
		if deps.ACFService == nil {
			writeJSONResponse(w, http.StatusOK, map[string]any{"reviews": []acf.BlindReview{}})
			return
		}
		revs, err := deps.ACFService.ListBlindReviews(r.Context(), r.URL.Query().Get("client_id"), r.URL.Query().Get("repo_path"))
		if err != nil {
			writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"reviews": revs})
	})

	mux.HandleFunc("POST /api/acf/clients/{id}/reviews/start", func(w http.ResponseWriter, r *http.Request) {
		if deps.ACFService == nil || deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "acf service unavailable"})
			return
		}
		var req struct {
			RepoPath         string          `json:"repo_path"`
			RefID            string          `json:"ref_id"`
			TicketID         string          `json:"ticket_id"`
			BuilderSessionID string          `json:"builder_session_id"`
			BuilderHarness   clients.Harness `json:"builder_harness"`
			DiffSummary      string          `json:"diff_summary"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		rec, err := deps.ClientStore.Get(r.PathValue("id"))
		if err != nil {
			writeJSONResponse(w, mapClientErr(err), map[string]string{"error": err.Error()})
			return
		}
		if rec.Broken {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "client profile is broken: " + rec.BrokenReason})
			return
		}
		if code, msg := verifyClientSession(deps, rec.Profile.ID, req.BuilderSessionID); code != 0 {
			writeJSONResponse(w, code, map[string]string{"error": msg})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		rev, err := deps.ACFService.StartBlindReview(ctx, acf.StartReviewRequest{
			ClientID: rec.Profile.ID, ClientRoot: rec.Profile.Root, RepoPath: req.RepoPath,
			RefID: req.RefID, TicketID: req.TicketID, BuilderSessionID: req.BuilderSessionID,
			BuilderHarness: req.BuilderHarness, DiffSummary: req.DiffSummary,
		})
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, acf.ErrPipelineRequired) {
				status = http.StatusConflict
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusCreated, map[string]any{"review": rev})
	})

	mux.HandleFunc("POST /api/acf/reviews/{id}/outcome", func(w http.ResponseWriter, r *http.Request) {
		if deps.ACFService == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "acf service unavailable"})
			return
		}
		var req struct {
			Verdict  string `json:"verdict"`
			Findings string `json:"findings"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		rev, err := deps.ACFService.RecordReviewOutcome(r.Context(), r.PathValue("id"), req.Verdict, req.Findings)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, acf.ErrReviewNotFound) {
				status = http.StatusNotFound
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"review": rev})
	})

	mux.HandleFunc("POST /api/acf/reviews/{id}/send-to-builder", func(w http.ResponseWriter, r *http.Request) {
		if deps.ACFService == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "acf service unavailable"})
			return
		}
		rev, err := deps.ACFService.MarkFindingsSentToBuilder(r.Context(), r.PathValue("id"))
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, acf.ErrReviewNotFound) {
				status = http.StatusNotFound
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"review": rev})
	})

	mux.HandleFunc("POST /api/acf/clients/{id}/metrics/record", func(w http.ResponseWriter, r *http.Request) {
		if deps.ACFService == nil || deps.ClientStore == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "acf service unavailable"})
			return
		}
		rec, err := deps.ClientStore.Get(r.PathValue("id"))
		if err != nil {
			writeJSONResponse(w, mapClientErr(err), map[string]string{"error": err.Error()})
			return
		}
		if rec.Broken {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "client profile is broken: " + rec.BrokenReason})
			return
		}
		var req acf.LocalMetricsRequest
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if code, msg := verifyClientSession(deps, rec.Profile.ID, req.SessionID); code != 0 {
			writeJSONResponse(w, code, map[string]string{"error": msg})
			return
		}
		out, err := deps.ACFService.RecordLocalMetrics(r.Context(), req)
		if err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]string{"output": out})
	})

	mux.HandleFunc("GET /api/inbox", func(w http.ResponseWriter, r *http.Request) {
		if deps.ACFService == nil {
			writeJSONResponse(w, http.StatusOK, map[string]any{"items": []acf.InboxItem{}})
			return
		}
		var recs []clients.Record
		if deps.ClientStore != nil {
			recs, _ = deps.ClientStore.List()
		}
		var writes []gitbroker.WriteRequest
		if deps.Broker != nil {
			writes = deps.Broker.PendingRequests()
		}
		var blocked []egress.BlockedEvent
		if deps.BlockedEvents != nil {
			blocked, _ = deps.BlockedEvents(r.Context())
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"items": deps.ACFService.BuildInbox(r.Context(), recs, writes, blocked)})
	})

	registerSnapshotRoutes(mux, deps)
}

func registerSnapshotRoutes(mux *http.ServeMux, deps FactoryDeps) {
	mux.HandleFunc("GET /api/clients/{id}/snapshots", func(w http.ResponseWriter, r *http.Request) {
		if deps.SnapshotManager == nil {
			writeJSONResponse(w, http.StatusOK, map[string]any{"snapshots": []sessions.Snapshot{}})
			return
		}
		snaps, err := deps.SnapshotManager.ListSnapshots(r.Context(), r.PathValue("id"), r.URL.Query().Get("project_path"))
		if err != nil {
			writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"snapshots": snaps})
	})

	mux.HandleFunc("POST /api/clients/{id}/snapshots", func(w http.ResponseWriter, r *http.Request) {
		if deps.SnapshotManager == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "snapshot manager unavailable"})
			return
		}
		var req struct {
			ProjectPath string `json:"project_path"`
			SessionID   string `json:"session_id"`
			Kind        string `json:"kind"`
		}
		if err := decodeJSONBody(r, &req); err != nil {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if code, msg := verifyClientSession(deps, r.PathValue("id"), req.SessionID); code != 0 {
			writeJSONResponse(w, code, map[string]string{"error": msg})
			return
		}
		snap, err := deps.SnapshotManager.CaptureSnapshot(r.Context(), sessions.SnapshotRequest{
			ClientID: r.PathValue("id"), ProjectPath: req.ProjectPath, SessionID: req.SessionID, Kind: req.Kind,
		})
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, sessions.ErrSnapshotOverlap) {
				status = http.StatusForbidden
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusCreated, map[string]any{"snapshot": snap})
	})

	mux.HandleFunc("GET /api/clients/{id}/snapshots/diff", func(w http.ResponseWriter, r *http.Request) {
		if deps.SnapshotManager == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "snapshot manager unavailable"})
			return
		}
		clientID := r.PathValue("id")
		fromID := strings.TrimSpace(r.URL.Query().Get("from"))
		toID := strings.TrimSpace(r.URL.Query().Get("to"))
		fromSnap, err := deps.SnapshotManager.GetSnapshot(r.Context(), fromID)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, sessions.ErrSnapshotNotFound) {
				status = http.StatusNotFound
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		toSnap, err := deps.SnapshotManager.GetSnapshot(r.Context(), toID)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, sessions.ErrSnapshotNotFound) {
				status = http.StatusNotFound
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		if fromSnap.ClientID != clientID || toSnap.ClientID != clientID {
			writeJSONResponse(w, http.StatusForbidden, map[string]string{"error": "snapshot does not belong to this client"})
			return
		}
		diff, err := deps.SnapshotManager.DiffSnapshots(r.Context(), fromID, toID)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, sessions.ErrSnapshotNotFound) {
				status = http.StatusNotFound
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, diff)
	})

	mux.HandleFunc("POST /api/clients/{id}/snapshots/{snapId}/restore", func(w http.ResponseWriter, r *http.Request) {
		if deps.SnapshotManager == nil {
			writeJSONResponse(w, http.StatusServiceUnavailable, map[string]string{"error": "snapshot manager unavailable"})
			return
		}
		clientID := r.PathValue("id")
		snapID := r.PathValue("snapId")
		existing, err := deps.SnapshotManager.GetSnapshot(r.Context(), snapID)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, sessions.ErrSnapshotNotFound) {
				status = http.StatusNotFound
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		if existing.ClientID != clientID {
			writeJSONResponse(w, http.StatusForbidden, map[string]string{"error": "snapshot does not belong to this client"})
			return
		}
		lockCheck := func(string) bool { return false }
		if deps.SessionManager != nil {
			lockCheck = deps.SessionManager.IsWriteLocked
		}
		snap, err := deps.SnapshotManager.RestoreSnapshot(r.Context(), snapID, lockCheck)
		if err != nil {
			status := http.StatusBadRequest
			switch {
			case errors.Is(err, sessions.ErrSnapshotNotFound):
				status = http.StatusNotFound
			case errors.Is(err, sessions.ErrSnapshotLocked):
				status = http.StatusConflict
			case errors.Is(err, sessions.ErrSnapshotOverlap):
				status = http.StatusForbidden
			}
			writeJSONResponse(w, status, map[string]string{"error": err.Error()})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]any{"snapshot": snap})
	})
}

func mapClientErr(err error) int {
	if errors.Is(err, clients.ErrClientNotFound) || errors.Is(err, clients.ErrInvalidProfile) {
		return http.StatusNotFound
	}
	return http.StatusInternalServerError
}
