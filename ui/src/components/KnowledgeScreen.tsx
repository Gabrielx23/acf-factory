import { useCallback, useEffect, useState } from "react";
import {
  fetchACFFingerprint,
  fetchACFRepo,
  flipACFStatus,
  installACF,
  runACFSkill,
  type KBNote,
  type RepoView,
} from "../api/acf";
import type { ClientRecord } from "../api/client";
import type { SessionInfo } from "../sessions/types";
import { HelpTooltip } from "./HelpTooltip";
import { SafeMarkdown } from "./SafeMarkdown";

export interface KnowledgeScreenProps {
  clients: readonly ClientRecord[];
  sessions: readonly SessionInfo[];
  initialClientId?: string | null;
  onJumpSession: (sessionId: string) => void;
  onCreateClient?: () => void;
}

export function KnowledgeScreen({ clients, sessions, initialClientId, onJumpSession, onCreateClient }: KnowledgeScreenProps) {
  const [clientId, setClientId] = useState(initialClientId ?? clients[0]?.profile.id ?? "");
  const [repoPath, setRepoPath] = useState(".");
  const [view, setView] = useState<RepoView | null>(null);
  const [selected, setSelected] = useState<KBNote | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const hasClients = clients.length > 0;
  const client = clients.find((c) => c.profile.id === clientId);
  const clientReady = Boolean(clientId && client && !client.broken);
  const projects = client?.profile.projects ?? [];

  const loadRepo = useCallback(async (cid: string, rp: string) => {
    if (!cid) return;
    try {
      const data = await fetchACFRepo(cid, rp);
      setView(data);
      setSelected((prev) => {
        if (!prev) return data.index ?? data.language[0] ?? data.architecture[0] ?? null;
        const all = [...(data.index ? [data.index] : []), ...data.language, ...data.decisions, ...data.architecture];
        return all.find((n) => n.path === prev.path) ?? data.index ?? data.language[0] ?? null;
      });
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load KB");
    }
  }, []);

  useEffect(() => {
    if (initialClientId) setClientId(initialClientId);
  }, [initialClientId]);

  useEffect(() => {
    if (clients.length === 0) {
      setClientId("");
      setView(null);
      setSelected(null);
      return;
    }
    setClientId((curr) => (curr && clients.some((c) => c.profile.id === curr) ? curr : initialClientId || clients[0].profile.id));
  }, [clients, initialClientId]);

  useEffect(() => {
    void loadRepo(clientId, repoPath);
  }, [clientId, repoPath, loadRepo]);

  // Live fingerprint poll for automatic screen refresh when files change on disk.
  useEffect(() => {
    if (!clientId || !view) return;
    const timer = window.setInterval(async () => {
      const fp = await fetchACFFingerprint(clientId, repoPath);
      if (fp && fp !== view.fingerprint) {
        void loadRepo(clientId, repoPath);
      }
    }, 5000);
    return () => window.clearInterval(timer);
  }, [clientId, repoPath, view, loadRepo]);

  const handleConfirm = async (note: KBNote, termName?: string) => {
    if (!clientReady) {
      setError("Create or select a ready client profile first.");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const res = await flipACFStatus(clientId, {
        repo_path: repoPath,
        note_path: note.path,
        new_status: "confirmed",
        term_name: termName,
        expected_hash: note.sha256,
      });
      if (res.conflict) {
        setNotice("File changed on disk; reloaded. Review and confirm again.");
      } else {
        setNotice(termName ? `Confirmed term ${termName}.` : `Confirmed ${note.name}.`);
      }
      await loadRepo(clientId, repoPath);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Confirmation refused");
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
      const run = await runACFSkill(clientId, { repo_path: repoPath, skill, target_path: targetPath, screen: "knowledge" });
      setNotice(`Started ${skill} session.`);
      if (run.session_id) onJumpSession(run.session_id);
    } catch (err) {
      setError(err instanceof Error ? err.message : `Failed to start ${skill}`);
    } finally {
      setBusy(false);
    }
  };

  const handleInstall = async (upgrade: boolean) => {
    if (!clientReady) {
      setError("Create or select a ready client profile first.");
      return;
    }
    const running = sessions.find((s) => s.clientId === clientId && s.status === "running");
    if (!running) {
      setError("Start a session for this client first so ACF install.sh runs inside a container.");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const res = await installACF(clientId, { repo_path: repoPath, session_id: running.id, upgrade, run_configure: !upgrade });
      setNotice(`ACF v${res.installed_version} ${upgrade ? "upgraded" : "installed"} inside session ${running.id}.`);
      await loadRepo(clientId, repoPath);
    } catch (err) {
      setError(err instanceof Error ? err.message : "ACF install failed");
    } finally {
      setBusy(false);
    }
  };

  const openByWikilink = (target: string) => {
    if (!view) return;
    const all = [...(view.index ? [view.index] : []), ...view.language, ...view.decisions, ...view.architecture];
    const hit = all.find((n) => n.name === target);
    if (hit) setSelected(hit);
  };

  return (
    <section aria-label="Knowledge" data-testid="knowledge-screen">
      <header className="acf-header" style={{ marginBottom: "16px" }}>
        <h1 className="acf-h1">KNOWLEDGE <span className="acf-h1__mark">BASE</span></h1>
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
            <HelpTooltip label="Client" text="Select which client profile to browse knowledge base files for." />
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
          {view && !view.acf_installed ? (
            <button type="button" className="acf-btn acf-btn--primary" disabled={busy || !clientReady} onClick={() => void handleInstall(false)}>
              INSTALL ACF {view.pinned_version}
            </button>
          ) : view && view.acf_version !== view.pinned_version && !view.read_only ? (
            <button type="button" className="acf-btn" disabled={busy || !clientReady} onClick={() => void handleInstall(true)}>
              UPGRADE TO {view.pinned_version}
            </button>
          ) : null}
          <button type="button" className="acf-btn" disabled={!clientReady} onClick={() => void loadRepo(clientId, repoPath)}>REFRESH</button>
        </div>
      </header>

      {client?.broken ? (
        <div className="acf-banner acf-banner--error" role="alert" style={{ marginBottom: "12px" }}>
          <span>BROKEN CLIENT PROFILE: {client.broken_reason ?? "Fix the client root path in Projects and repos before launching skills."}</span>
        </div>
      ) : null}
      {view?.warning ? (
        <div className="acf-banner" role="alert" style={{ background: "#FFE680", color: "var(--acf-ink)", marginBottom: "12px" }}>
          <span>{view.warning}</span>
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
          <article className="acf-card" aria-label="KB navigation">
            <div className="acf-card__header">
              <h2 className="acf-h2">ACF {view?.acf_version || "none"} · {view?.kb_layout || "none"}</h2>
              {view?.read_only ? <span className="acf-status-badge acf-status-badge--error">READ-ONLY</span> : null}
            </div>

            <div className="acf-list">
              {view?.index ? (
                <button type="button" className="acf-btn" onClick={() => setSelected(view.index ?? null)}>INDEX.md</button>
              ) : null}

              <h3 className="acf-h2" style={{ fontSize: "13px", marginTop: "8px" }}>Language ({view?.language.length ?? 0})</h3>
              {view?.language.map((n) => (
                <div key={n.path} className="acf-row">
                  <div className="acf-row__meta">
                    <button type="button" className="acf-btn" style={{ justifyContent: "flex-start" }} onClick={() => setSelected(n)}>
                      {n.name}
                    </button>
                    <span className={`acf-status-badge ${n.status === "confirmed" ? "acf-status-badge--running" : "acf-status-badge--needs_input"}`}>
                      {n.status.toUpperCase()}
                    </span>
                  </div>
                  <div className="acf-toolbar">
                    {n.status !== "confirmed" && !view.read_only ? (
                      <button type="button" className="acf-btn acf-btn--primary" disabled={busy || !clientReady} onClick={() => void handleConfirm(n)}>
                        CONFIRM TERM
                      </button>
                    ) : null}
                    <button type="button" className="acf-btn" disabled={busy || !clientReady} onClick={() => void handleSkill("probe", n.path)}>
                      PROBE TERM
                    </button>
                  </div>
                </div>
              ))}

              <h3 className="acf-h2" style={{ fontSize: "13px", marginTop: "8px" }}>Architecture C1/C2 ({view?.architecture.length ?? 0})</h3>
              {view?.architecture.map((n) => (
                <button key={n.path} type="button" className="acf-btn" style={{ justifyContent: "space-between" }} onClick={() => setSelected(n)}>
                  <span>{n.name}</span>
                  <span className="acf-mono">{n.level?.toUpperCase() || "ARCH"}</span>
                </button>
              ))}

              <h3 className="acf-h2" style={{ fontSize: "13px", marginTop: "8px" }}>Raw Inbox ({view?.raw_inbox.length ?? 0})</h3>
              {view?.raw_inbox.length === 0 ? <p className="acf-muted">Inbox empty.</p> : view?.raw_inbox.map((rf) => (
                <div key={rf.path} className="acf-row">
                  <span className="acf-mono">{rf.name}</span>
                  <button type="button" className="acf-btn acf-btn--primary" disabled={busy || !clientReady} onClick={() => void handleSkill("kb-ingest", rf.path)}>
                    INGEST
                  </button>
                </div>
              ))}

              <h3 className="acf-h2" style={{ fontSize: "13px", marginTop: "8px" }}>Session-Sync Drafts ({view?.session_sync_drafts.length ?? 0})</h3>
              {view?.session_sync_drafts.map((d) => (
                <button key={d.path} type="button" className="acf-btn" onClick={() => setSelected(d)}>{d.name} ({d.status})</button>
              ))}

              {view && view.unreadable_files.length > 0 ? (
                <div data-testid="unreadable-files">
                  <h3 className="acf-h2" style={{ fontSize: "13px", marginTop: "8px" }}>Unreadable ({view.unreadable_files.length})</h3>
                  {view.unreadable_files.map((u) => (
                    <div key={u.path} className="acf-row">
                      <span className="acf-mono">{u.path}</span>
                      <span className="acf-status-badge acf-status-badge--error">UNREADABLE</span>
                      <span className="acf-muted">{u.reason}</span>
                    </div>
                  ))}
                </div>
              ) : null}

              {view && view.broken_links.length > 0 ? (
                <div>
                  <h3 className="acf-h2" style={{ fontSize: "13px", marginTop: "8px" }}>Broken Links ({view.broken_links.length})</h3>
                  {view.broken_links.map((b, i) => (
                    <div key={`${b.source}-${b.target}-${i}`} className="acf-mono acf-muted">
                      {b.source} → [[{b.target}]]
                    </div>
                  ))}
                </div>
              ) : null}
            </div>
          </article>

          <article className="acf-card" aria-label="Note viewer">
            <div className="acf-card__header">
              <h2 className="acf-h2">{selected ? selected.title : "Select a note"}</h2>
              {selected ? <span className="acf-status-badge acf-status-badge--idle">{selected.status.toUpperCase()}</span> : null}
            </div>
            {selected ? (
              <>
                <div className="acf-mono acf-muted" style={{ marginBottom: "8px" }}>{selected.path}</div>
                {selected.terms && selected.terms.length > 0 && !view?.read_only ? (
                  <div className="acf-list" style={{ marginBottom: "12px" }}>
                    {selected.terms.filter((t) => t.status !== "confirmed").map((t) => (
                      <div key={t.name} className="acf-row">
                        <span>{t.name}</span>
                        <button type="button" className="acf-btn acf-btn--primary" disabled={busy || !clientReady} onClick={() => void handleConfirm(selected, t.name)}>
                          CONFIRM {t.name}
                        </button>
                      </div>
                    ))}
                  </div>
                ) : null}
                <SafeMarkdown content={selected.content} onWikilinkClick={openByWikilink} />
              </>
            ) : (
              <p className="acf-muted">Pick a note from the left to preview it safely.</p>
            )}
          </article>
        </div>
      )}
    </section>
  );
}
