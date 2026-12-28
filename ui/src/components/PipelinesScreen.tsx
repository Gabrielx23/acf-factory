import { useCallback, useEffect, useState } from "react";
import {
  captureSnapshot,
  fetchACFRepo,
  fetchBlindReviews,
  fetchPipelineRuns,
  fetchSnapshotDiff,
  fetchSnapshots,
  recordLocalMetrics,
  restoreSnapshot,
  runLocalPipeline,
  sendReviewToBuilder,
  startBlindReview,
  type BlindReview,
  type PipelineRun,
  type RepoView,
  type SnapshotDiff,
  type SnapshotInfo,
} from "../api/acf";
import type { ClientRecord } from "../api/client";
import type { SessionInfo } from "../sessions/types";
import { HelpTooltip } from "./HelpTooltip";

export interface PipelinesScreenProps {
  clients: readonly ClientRecord[];
  sessions: readonly SessionInfo[];
  initialClientId?: string | null;
  onJumpSession: (sessionId: string) => void;
  onCreateClient?: () => void;
}

export function PipelinesScreen({ clients, sessions, initialClientId, onJumpSession, onCreateClient }: PipelinesScreenProps) {
  const [clientId, setClientId] = useState(initialClientId ?? clients[0]?.profile.id ?? "");
  const [repoPath, setRepoPath] = useState(".");
  const [confirmRestoreId, setConfirmRestoreId] = useState<string | null>(null);
  const [refId, setRefId] = useState("HEAD");
  const [ticketId, setTicketId] = useState("");
  const [view, setView] = useState<RepoView | null>(null);
  const [runs, setRuns] = useState<PipelineRun[]>([]);
  const [reviews, setReviews] = useState<BlindReview[]>([]);
  const [snapshots, setSnapshots] = useState<SnapshotInfo[]>([]);
  const [snapDiff, setSnapDiff] = useState<SnapshotDiff | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const hasClients = clients.length > 0;
  const client = clients.find((c) => c.profile.id === clientId);
  const clientReady = Boolean(clientId && client && !client.broken);
  const projects = client?.profile.projects ?? [];
  const activeProject = projects.find((p) => p.path === repoPath);
  const runningSession = sessions.find((s) => s.clientId === clientId && s.status === "running");

  const load = useCallback(async (cid: string, rp: string) => {
    if (!cid) return;
    try {
      const [repoData, pRuns, revs, snaps] = await Promise.all([
        fetchACFRepo(cid, rp),
        fetchPipelineRuns(cid, rp),
        fetchBlindReviews(cid, rp),
        fetchSnapshots(cid, rp),
      ]);
      setView(repoData);
      setRuns(pRuns);
      setReviews(revs);
      setSnapshots(snaps);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load pipelines");
    }
  }, []);

  useEffect(() => {
    if (initialClientId) setClientId(initialClientId);
  }, [initialClientId]);

  useEffect(() => {
    if (clients.length === 0) {
      setClientId("");
      setView(null);
      setRuns([]);
      setReviews([]);
      setSnapshots([]);
      setSnapDiff(null);
      return;
    }
    setClientId((curr) => (curr && clients.some((c) => c.profile.id === curr) ? curr : initialClientId || clients[0].profile.id));
  }, [clients, initialClientId]);

  useEffect(() => {
    void load(clientId, repoPath);
  }, [clientId, repoPath, load]);

  const handleRunPipeline = async () => {
    if (!clientReady) {
      setError("Create or select a ready client profile first.");
      return;
    }
    if (!runningSession) {
      setError("Start a running session for this client before running local-pipeline.sh.");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const r = await runLocalPipeline(clientId, { repo_path: repoPath, ref_id: refId.trim() || "HEAD", session_id: runningSession.id });
      setNotice(`Pipeline ${r.status.toUpperCase()} for ${r.ref_id}.`);
      await load(clientId, repoPath);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Pipeline run failed");
    } finally {
      setBusy(false);
    }
  };

  const handleStartReview = async () => {
    if (!clientReady) {
      setError("Create or select a ready client profile first.");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const rev = await startBlindReview(clientId, {
        repo_path: repoPath,
        ref_id: refId.trim() || "HEAD",
        ticket_id: ticketId.trim() || undefined,
        builder_session_id: runningSession?.id,
        builder_harness: runningSession?.harness === "agy" ? "agy" : "claude",
      });
      setNotice(`Started ${rev.family_mode} blind review (${rev.review_harness}).`);
      if (rev.review_session_id) onJumpSession(rev.review_session_id);
      await load(clientId, repoPath);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Blind review refused");
    } finally {
      setBusy(false);
    }
  };

  const handleSendToBuilder = async (revId: string) => {
    setBusy(true);
    setError(null);
    try {
      await sendReviewToBuilder(revId);
      setNotice("Findings marked sent to builder.");
      await load(clientId, repoPath);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to send findings");
    } finally {
      setBusy(false);
    }
  };

  const handleRecordMetrics = async () => {
    if (!clientReady) {
      setError("Create or select a ready client profile first.");
      return;
    }
    if (!runningSession) {
      setError("Start a running session to execute collect-metrics.sh --local inside a container.");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const latestRev = reviews[0];
      await recordLocalMetrics(clientId, {
        session_id: runningSession.id,
        repo_path: repoPath,
        job_type: "build-from-spec",
        approved: latestRev?.verdict === "APPROVE",
        rework: 0,
      });
      setNotice("Appended local metrics row (unreported tokens/cost left empty).");
      await load(clientId, repoPath);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to record metrics");
    } finally {
      setBusy(false);
    }
  };

  const handleSnapshotCapture = async () => {
    if (!clientReady) {
      setError("Create or select a ready client profile first.");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const sn = await captureSnapshot(clientId, repoPath, "manual");
      setNotice(`Captured snapshot ${sn.id} (${sn.file_count} files).`);
      await load(clientId, repoPath);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Snapshot failed");
    } finally {
      setBusy(false);
    }
  };

  const handleDiffLatest = async () => {
    if (!clientReady) {
      setError("Create or select a ready client profile first.");
      return;
    }
    if (snapshots.length < 2) return;
    setError(null);
    try {
      const d = await fetchSnapshotDiff(clientId, snapshots[1].id, snapshots[0].id);
      setSnapDiff(d);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Snapshot diff failed");
    }
  };

  const handleRestore = async (snapId: string) => {
    if (!clientReady) {
      setError("Create or select a ready client profile first.");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await restoreSnapshot(clientId, snapId);
      setNotice(`Restored snapshot ${snapId}.`);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Snapshot restore failed");
    } finally {
      setBusy(false);
    }
  };

  const chartRows = (view?.metrics ?? []).slice(-10);

  return (
    <section aria-label="Pipelines and reviews" data-testid="pipelines-screen">
      <header className="acf-header" style={{ marginBottom: "16px" }}>
        <h1 className="acf-h1">PIPELINES &amp; <span className="acf-h1__mark">REVIEWS</span></h1>
        <div className="acf-toolbar">
          <span className="acf-inline-control">
            <select
              className="acf-select"
              aria-label="Client"
              disabled={!hasClients}
              value={hasClients ? clientId : ""}
              onChange={(e) => { setClientId(e.target.value); setRepoPath("."); }}
            >
              {hasClients
                ? clients.map((c) => <option key={c.profile.id} value={c.profile.id}>{c.profile.name}</option>)
                : <option value="">No clients configured</option>}
            </select>
            <HelpTooltip label="Client" text="Select which client profile to run pipelines, reviews, and snapshots for." />
          </span>
          <span className="acf-inline-control">
            <select
              className="acf-select"
              aria-label="Repository"
              disabled={!hasClients}
              value={repoPath}
              onChange={(e) => setRepoPath(e.target.value)}
            >
              <option value=".">(client root)</option>
              {projects.map((p) => <option key={p.path} value={p.path}>{p.name || p.path}</option>)}
            </select>
            <HelpTooltip label="Repository" text="Choose a configured repo/folder inside the client root, or (client root) for the root directory itself." />
          </span>
          <span className="acf-inline-control">
            <input
              className="acf-input"
              aria-label="Ref ID"
              disabled={!clientReady}
              value={refId}
              onChange={(e) => setRefId(e.target.value)}
              placeholder="commit SHA / snapshot fp"
            />
            <HelpTooltip label="Ref ID" text="Git commit SHA/ref (e.g. HEAD) or plain-folder snapshot fingerprint that pipeline and blind-review results bind to." />
          </span>
          <span className="acf-inline-control">
            <input
              className="acf-input"
              aria-label="Ticket ID"
              disabled={!clientReady}
              value={ticketId}
              onChange={(e) => setTicketId(e.target.value)}
              placeholder="ticket (optional)"
            />
            <HelpTooltip label="Ticket ID" text="Optional ticket label attached to the blind review record (e.g. T-32)." />
          </span>
          <button type="button" className="acf-btn acf-btn--primary" disabled={busy || !clientReady} onClick={() => void handleRunPipeline()}>
            RUN LOCAL PIPELINE
          </button>
          <button type="button" className="acf-btn" disabled={busy || !clientReady} onClick={() => void handleStartReview()}>
            START BLIND REVIEW
          </button>
        </div>
      </header>

      {client?.broken ? (
        <div className="acf-banner acf-banner--error" role="alert" style={{ marginBottom: "12px" }}>
          <span>BROKEN CLIENT PROFILE: {client.broken_reason ?? "Fix the client root path in Projects and repos before launching skills."}</span>
        </div>
      ) : null}
      {view && !view.local_checks_found ? (
        <div className="acf-banner" role="alert" style={{ background: "#FFE680", color: "var(--acf-ink)", marginBottom: "12px" }}>
          <span>Project checks missing (`acf-project/local-checks.sh` not found); pipeline will run KB link checks only.</span>
        </div>
      ) : null}
      {error ? <div className="acf-banner acf-banner--error" role="alert" style={{ marginBottom: "12px" }}><span>{error}</span></div> : null}
      {notice ? <div className="acf-banner" role="status" style={{ marginBottom: "12px" }}><span>{notice}</span></div> : null}

      {!hasClients ? (
        <div className="acf-card" data-testid="no-clients-empty" style={{ display: "flex", flexDirection: "column", gap: "12px", alignItems: "flex-start" }}>
          <h2 className="acf-h2">No client profiles yet</h2>
          <p className="acf-muted">Create a client profile first to configure a host folder and launch ACF skills or inspect repositories.</p>
          {onCreateClient ? (
            <button type="button" className="acf-btn acf-btn--primary" onClick={onCreateClient}>
              CREATE CLIENT PROFILE
            </button>
          ) : null}
        </div>
      ) : (
        <div className="acf-grid">
          <article className="acf-card" aria-label="Local pipeline runs">
            <div className="acf-card__header">
              <h2 className="acf-h2">Local Pipeline Runs ({runs.length})</h2>
            </div>
            {runs.length === 0 ? <p className="acf-muted">No local pipeline runs recorded yet.</p> : (
              <div className="acf-list">
                {runs.map((r) => (
                  <div key={r.id} className="acf-row" style={{ flexDirection: "column", alignItems: "stretch" }}>
                    <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center" }}>
                      <span className="acf-mono">{r.ref_id}</span>
                      <span className={`acf-status-badge ${r.status === "passed" ? "acf-status-badge--running" : "acf-status-badge--error"}`}>
                        {r.status.toUpperCase()}
                      </span>
                    </div>
                    {r.steps?.map((st) => (
                      <details key={`${r.id}-${st.order}`} style={{ marginTop: "6px" }}>
                        <summary className="acf-mono" style={{ cursor: "pointer" }}>
                          [{st.status.toUpperCase()}] {st.name}
                        </summary>
                        {st.log ? <pre className="acf-mono" style={{ whiteSpace: "pre-wrap", fontSize: "12px", background: "var(--acf-paper-2)", padding: "8px" }}>{st.log}</pre> : null}
                      </details>
                    ))}
                  </div>
                ))}
              </div>
            )}
          </article>

          <article className="acf-card" aria-label="Blind reviews">
            <div className="acf-card__header">
              <h2 className="acf-h2">Blind Reviews ({reviews.length})</h2>
            </div>
            {reviews.length === 0 ? <p className="acf-muted">No blind reviews recorded yet.</p> : (
              <div className="acf-list">
                {reviews.map((rev) => (
                  <div key={rev.id} className="acf-row" style={{ flexDirection: "column", alignItems: "stretch" }}>
                    <div style={{ display: "flex", justifyContent: "space-between", alignItems: "center", gap: "8px" }}>
                      <span className="acf-mono">{rev.ticket_id || rev.ref_id} · {rev.review_harness} ({rev.family_mode})</span>
                      <span className={`acf-status-badge ${rev.verdict === "APPROVE" ? "acf-status-badge--running" : "acf-status-badge--needs_input"}`}>
                        {rev.verdict}
                      </span>
                    </div>
                    {rev.findings ? <p style={{ margin: "6px 0" }}>{rev.findings}</p> : null}
                    {rev.findings && !rev.sent_to_builder_at ? (
                      <button type="button" className="acf-btn" disabled={busy || !clientReady} onClick={() => void handleSendToBuilder(rev.id)}>
                        SEND TO BUILDER
                      </button>
                    ) : rev.sent_to_builder_at ? (
                      <span className="acf-mono acf-muted">Sent to builder</span>
                    ) : null}
                  </div>
                ))}
              </div>
            )}
          </article>

          <article className="acf-card" aria-label="Metrics chart">
            <div className="acf-card__header">
              <h2 className="acf-h2">Metrics ({view?.metrics.length ?? 0})</h2>
              <button type="button" className="acf-btn" disabled={busy || !clientReady} onClick={() => void handleRecordMetrics()}>
                RECORD LOCAL METRICS
              </button>
            </div>
            {chartRows.length === 0 ? <p className="acf-muted">No metrics rows in acf-project/metrics.md yet.</p> : (
              <>
                <svg viewBox="0 0 360 120" width="100%" height="120" role="img" aria-label="First-pass approval chart" style={{ border: "1px solid var(--acf-ink)", background: "var(--acf-paper-2)", marginBottom: "8px" }}>
                  {chartRows.map((m, idx) => {
                    const pct = parseFloat(m.first_pass_rate.replace("%", "")) || 0;
                    const h = Math.max(4, Math.round((pct / 100) * 90));
                    const barW = Math.max(16, Math.floor(320 / chartRows.length) - 6);
                    const x = 16 + idx * (barW + 6);
                    return (
                      <rect key={`${m.week}-${idx}`} x={x} y={104 - h} width={barW} height={h} fill={pct >= 100 ? "#FFD600" : "#111111"} stroke="#111111" strokeWidth="1" />
                    );
                  })}
                </svg>
                <div className="acf-list">
                  {chartRows.slice().reverse().map((m, i) => (
                    <div key={`${m.week}-${i}`} className="acf-mono" style={{ fontSize: "12px" }}>
                      {m.week} · {m.job_type} · FPA {m.first_pass_rate} · rework {m.avg_rework_cycles}
                    </div>
                  ))}
                </div>
              </>
            )}
          </article>

          <article className="acf-card" aria-label="Plain-folder snapshots">
            <div className="acf-card__header">
              <h2 className="acf-h2">
                {activeProject?.kind === "plain-folder" ? "Plain-Folder Snapshots" : "Snapshots & Retrospectives"} ({snapshots.length})
              </h2>
              <div className="acf-toolbar">
                <button type="button" className="acf-btn" disabled={busy || !clientReady} onClick={() => void handleSnapshotCapture()}>CAPTURE</button>
                {snapshots.length >= 2 ? (
                  <button type="button" className="acf-btn" disabled={!clientReady} onClick={() => void handleDiffLatest()}>DIFF LATEST</button>
                ) : null}
              </div>
            </div>
            {snapshots.length === 0 ? <p className="acf-muted">No snapshots captured yet.</p> : (
              <div className="acf-list">
                {snapshots.map((sn) => (
                  <div key={sn.id} className="acf-row">
                    <div className="acf-row__meta">
                      <span className="acf-mono">{sn.id} ({sn.kind})</span>
                      <span className="acf-mono acf-muted">{sn.file_count} files · fp {sn.fingerprint.slice(0, 10)}</span>
                    </div>
                    {confirmRestoreId === sn.id ? (
                      <div className="acf-toolbar">
                        <button type="button" className="acf-btn acf-btn--danger" disabled={busy || !clientReady} onClick={() => { setConfirmRestoreId(null); void handleRestore(sn.id); }}>
                          CONFIRM RESTORE
                        </button>
                        <button type="button" className="acf-btn" onClick={() => setConfirmRestoreId(null)}>
                          CANCEL
                        </button>
                      </div>
                    ) : (
                      <button type="button" className="acf-btn acf-btn--danger" disabled={busy || !clientReady} onClick={() => setConfirmRestoreId(sn.id)}>
                        RESTORE
                      </button>
                    )}
                  </div>
                ))}
              </div>
            )}
            {snapDiff ? (
              <pre className="acf-mono" style={{ marginTop: "8px", maxHeight: "180px", overflow: "auto", background: "var(--acf-paper-2)", padding: "8px", fontSize: "12px" }}>
                {snapDiff.text || "(no differences)"}
              </pre>
            ) : null}
            {view && view.retrospectives.length > 0 ? (
              <div style={{ marginTop: "12px" }}>
                <h3 className="acf-h2" style={{ fontSize: "13px" }}>Retrospectives ({view.retrospectives.length})</h3>
                {view.retrospectives.map((rt) => <div key={rt.path} className="acf-mono">{rt.title}</div>)}
              </div>
            ) : null}
          </article>
        </div>
      )}
    </section>
  );
}
