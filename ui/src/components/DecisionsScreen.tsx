import { useCallback, useEffect, useState } from "react";
import { fetchACFRepo, flipACFStatus, runACFSkill, type KBNote, type RepoView } from "../api/acf";
import type { ClientRecord } from "../api/client";
import { HelpTooltip } from "./HelpTooltip";
import { SafeMarkdown } from "./SafeMarkdown";

export interface DecisionsScreenProps {
  clients: readonly ClientRecord[];
  initialClientId?: string | null;
  onJumpSession: (sessionId: string) => void;
  onCreateClient?: () => void;
}

export function DecisionsScreen({ clients, initialClientId, onJumpSession, onCreateClient }: DecisionsScreenProps) {
  const [clientId, setClientId] = useState(initialClientId ?? clients[0]?.profile.id ?? "");
  const [repoPath, setRepoPath] = useState(".");
  const [view, setView] = useState<RepoView | null>(null);
  const [selectedPath, setSelectedPath] = useState<string>("");
  const [supersedeTarget, setSupersedeTarget] = useState("");
  const [approver, setApprover] = useState("Gabriel");
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const hasClients = clients.length > 0;
  const client = clients.find((c) => c.profile.id === clientId);
  const clientReady = Boolean(clientId && client && !client.broken);
  const projects = client?.profile.projects ?? [];

  const load = useCallback(async (cid: string, rp: string) => {
    if (!cid) return;
    try {
      const data = await fetchACFRepo(cid, rp);
      setView(data);
      setSelectedPath((curr) => (curr && data.decisions.some((d) => d.path === curr) ? curr : data.decisions[0]?.path ?? ""));
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load decisions");
    }
  }, []);

  useEffect(() => {
    if (initialClientId) setClientId(initialClientId);
  }, [initialClientId]);

  useEffect(() => {
    if (clients.length === 0) {
      setClientId("");
      setView(null);
      setSelectedPath("");
      return;
    }
    setClientId((curr) => (curr && clients.some((c) => c.profile.id === curr) ? curr : initialClientId || clients[0].profile.id));
  }, [clients, initialClientId]);

  useEffect(() => {
    void load(clientId, repoPath);
  }, [clientId, repoPath, load]);

  const selected: KBNote | undefined = view?.decisions.find((d) => d.path === selectedPath);

  const handleFlip = async (newStatus: string) => {
    if (!clientReady) {
      setError("Create or select a ready client profile first.");
      return;
    }
    if (!selected) return;
    setBusy(true);
    setError(null);
    setNotice(null);
    try {
      const res = await flipACFStatus(clientId, {
        repo_path: repoPath,
        note_path: selected.path,
        new_status: newStatus,
        approver: approver.trim() || "user",
        expected_hash: selected.sha256,
      });
      if (res.conflict) {
        setNotice("ADR changed on disk since it was loaded; reloaded latest copy. Review and try again.");
      } else {
        setNotice(`Updated ${selected.id || selected.name} status to ${newStatus}.`);
      }
      await load(clientId, repoPath);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Status flip refused");
    } finally {
      setBusy(false);
    }
  };

  const handleSkill = async (skill: string, targetPath?: string) => {
    if (!clientReady) {
      setError("Create or select a ready client profile first.");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const run = await runACFSkill(clientId, { repo_path: repoPath, skill, target_path: targetPath, screen: "decisions" });
      if (run.session_id) onJumpSession(run.session_id);
    } catch (err) {
      setError(err instanceof Error ? err.message : `Failed to launch ${skill}`);
    } finally {
      setBusy(false);
    }
  };

  return (
    <section aria-label="Decisions" data-testid="decisions-screen">
      <header className="acf-header" style={{ marginBottom: "16px" }}>
        <h1 className="acf-h1">DECISION <span className="acf-h1__mark">RECORDS</span></h1>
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
            <HelpTooltip label="Client" text="Select which client profile to inspect ADRs for." />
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
          <button
            type="button"
            className="acf-btn acf-btn--primary"
            disabled={busy || !clientReady}
            onClick={() => void handleSkill("decision-record")}
          >
            NEW DECISION RECORD
          </button>
        </div>
      </header>

      {client?.broken ? (
        <div className="acf-banner acf-banner--error" role="alert" style={{ marginBottom: "12px" }}>
          <span>BROKEN CLIENT PROFILE: {client.broken_reason ?? "Fix the client root path in Projects and repos before launching skills."}</span>
        </div>
      ) : null}
      {view?.warning ? <div className="acf-banner" role="alert" style={{ background: "#FFE680", color: "var(--acf-ink)", marginBottom: "12px" }}><span>{view.warning}</span></div> : null}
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
          <article className="acf-card" aria-label="ADR list">
            <div className="acf-card__header">
              <h2 className="acf-h2">ADRs ({view?.decisions.length ?? 0})</h2>
            </div>
            <div className="acf-list">
              {view?.decisions.map((adr) => (
                <button
                  key={adr.path}
                  type="button"
                  className={`acf-btn${adr.path === selectedPath ? " acf-btn--primary" : ""}`}
                  style={{ justifyContent: "space-between", width: "100%" }}
                  onClick={() => setSelectedPath(adr.path)}
                >
                  <span>{adr.id || adr.name} · {adr.updated || ""}</span>
                  <span className="acf-status-badge acf-status-badge--idle">{adr.status.toUpperCase()}</span>
                </button>
              ))}
            </div>
          </article>

          <article className="acf-card" aria-label="ADR preview">
            {selected ? (
              <>
                <div className="acf-card__header">
                  <h2 className="acf-h2">{selected.title}</h2>
                  <span className="acf-status-badge acf-status-badge--needs_input">{selected.status.toUpperCase()}</span>
                </div>
                <div className="acf-toolbar" style={{ marginBottom: "12px", flexWrap: "wrap" }}>
                  <span className="acf-inline-control">
                    <input
                      className="acf-input"
                      aria-label="Approver name"
                      value={approver}
                      onChange={(e) => setApprover(e.target.value)}
                      placeholder="Approver"
                    />
                    <HelpTooltip label="Approver name" text="Name recorded in the ADR frontmatter and audit log when accepting, rejecting, or superseding." />
                  </span>
                  <button type="button" className="acf-btn acf-btn--primary" disabled={busy || !clientReady || view?.read_only} onClick={() => void handleFlip("Accepted")}>
                    ACCEPT
                  </button>
                  <button type="button" className="acf-btn acf-btn--danger" disabled={busy || !clientReady || view?.read_only} onClick={() => void handleFlip("Rejected")}>
                    REJECT
                  </button>
                  <span className="acf-inline-control">
                    <input
                      className="acf-input"
                      aria-label="Supersede target ADR"
                      value={supersedeTarget}
                      onChange={(e) => setSupersedeTarget(e.target.value)}
                      placeholder="ADR-YYY"
                    />
                    <HelpTooltip label="Supersede target ADR" text="ID of the newer ADR replacing this decision (e.g. ADR-021)." />
                  </span>
                  <button
                    type="button"
                    className="acf-btn"
                    disabled={busy || !clientReady || view?.read_only || !supersedeTarget.trim()}
                    onClick={() => void handleFlip(`Superseded by [[${supersedeTarget.trim()}]]`)}
                  >
                    SUPERSEDE
                  </button>
                  <button type="button" className="acf-btn" disabled={busy || !clientReady} onClick={() => void handleSkill("grill-me", selected.path)}>
                    GRILL ME
                  </button>
                </div>
                <SafeMarkdown content={selected.content} />
              </>
            ) : (
              <p className="acf-muted">No ADRs found in this repository.</p>
            )}
          </article>
        </div>
      )}
    </section>
  );
}
