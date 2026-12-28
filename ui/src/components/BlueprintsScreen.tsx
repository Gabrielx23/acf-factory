import { useCallback, useEffect, useState } from "react";
import { fetchACFRepo, fetchSkillRuns, runACFSkill, type RepoView, type SkillRun, type TicketSummary } from "../api/acf";
import { createTicketWorktree, type ClientRecord, type StartSessionInput } from "../api/client";
import { HelpTooltip } from "./HelpTooltip";

export interface BlueprintsScreenProps {
  clients: readonly ClientRecord[];
  initialClientId?: string | null;
  onStartSession: (input: StartSessionInput) => Promise<unknown>;
  onJumpSession: (sessionId: string) => void;
  onCreateClient?: () => void;
}

export function BlueprintsScreen({ clients, initialClientId, onStartSession, onJumpSession, onCreateClient }: BlueprintsScreenProps) {
  const [clientId, setClientId] = useState(initialClientId ?? clients[0]?.profile.id ?? "");
  const [repoPath, setRepoPath] = useState(".");
  const [view, setView] = useState<RepoView | null>(null);
  const [skillRuns, setSkillRuns] = useState<SkillRun[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const hasClients = clients.length > 0;
  const client = clients.find((c) => c.profile.id === clientId);
  const clientReady = Boolean(clientId && client && !client.broken);
  const projects = client?.profile.projects ?? [];
  const activeProject = projects.find((p) => p.path === repoPath);

  const load = useCallback(async (cid: string, rp: string) => {
    if (!cid) return;
    try {
      const [repoData, runs] = await Promise.all([fetchACFRepo(cid, rp), fetchSkillRuns(cid, "blueprints")]);
      setView(repoData);
      setSkillRuns(runs);
      setError(null);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to load blueprints");
    }
  }, []);

  useEffect(() => {
    if (initialClientId) setClientId(initialClientId);
  }, [initialClientId]);

  useEffect(() => {
    if (clients.length === 0) {
      setClientId("");
      setView(null);
      setSkillRuns([]);
      return;
    }
    setClientId((curr) => (curr && clients.some((c) => c.profile.id === curr) ? curr : initialClientId || clients[0].profile.id));
  }, [clients, initialClientId]);

  useEffect(() => {
    void load(clientId, repoPath);
  }, [clientId, repoPath, load]);

  const handleStartTicket = async (t: TicketSummary) => {
    if (!clientReady) {
      setError("Create or select a ready client profile first.");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      let workDir = repoPath === "." ? undefined : repoPath;
      const branch = `feat/${t.id.toLowerCase()}`;
      if (activeProject?.kind === "git") {
        const wt = await createTicketWorktree(clientId, activeProject.path, t.id, branch);
        workDir = wt.rel_path;
      }
      await onStartSession({
        client_id: clientId,
        ticket_id: t.id,
        ticket_branch: activeProject?.kind === "git" ? branch : undefined,
        work_dir: workDir,
      });
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to start ticket");
    } finally {
      setBusy(false);
    }
  };

  const handleKickoff = async () => {
    if (!clientReady) {
      setError("Create or select a ready client profile first.");
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const run = await runACFSkill(clientId, { repo_path: repoPath, skill: "kickoff", screen: "blueprints" });
      setSkillRuns((prev) => [run, ...prev]);
      if (run.session_id) onJumpSession(run.session_id);
    } catch (err) {
      setError(err instanceof Error ? err.message : "Failed to launch kickoff");
    } finally {
      setBusy(false);
    }
  };

  const states = ["ready", "in_progress", "blocked", "done"];
  const grouped = states
    .map((st) => ({ state: st, tickets: (view?.tickets ?? []).filter((t) => (t.state || "ready") === st) }))
    .filter((g) => g.tickets.length > 0);

  return (
    <section aria-label="Blueprints" data-testid="blueprints-screen">
      <header className="acf-header" style={{ marginBottom: "16px" }}>
        <h1 className="acf-h1">BLUEPRINTS &amp; <span className="acf-h1__mark">TICKETS</span></h1>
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
            <HelpTooltip label="Client" text="Select which client profile to view blueprints and tickets for." />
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
            onClick={() => void handleKickoff()}
          >
            KICKOFF NEW BLUEPRINT
          </button>
        </div>
      </header>

      {client?.broken ? (
        <div className="acf-banner acf-banner--error" role="alert" style={{ marginBottom: "12px" }}>
          <span>BROKEN CLIENT PROFILE: {client.broken_reason ?? "Fix the client root path in Projects and repos before launching skills."}</span>
        </div>
      ) : null}
      {error ? <div className="acf-banner acf-banner--error" role="alert" style={{ marginBottom: "12px" }}><span>{error}</span></div> : null}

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
        <>
          {skillRuns.length > 0 ? (
            <article className="acf-card" style={{ marginBottom: "16px" }} aria-label="Recent skill runs">
              <h2 className="acf-h2" style={{ marginBottom: "8px" }}>Recent Skill Runs</h2>
              <div className="acf-list">
                {skillRuns.slice(0, 3).map((r) => (
                  <div key={r.id} className="acf-row">
                    <span className="acf-mono">{r.skill} · {r.harness} · {r.result || r.status}</span>
                    <span className="acf-status-badge acf-status-badge--idle">{r.status.toUpperCase()}</span>
                  </div>
                ))}
              </div>
            </article>
          ) : null}

          {grouped.length === 0 ? (
            <div className="acf-card"><p className="acf-muted">No tickets found in this repository yet.</p></div>
          ) : (
            <div className="acf-grid">
              {grouped.map((group) => (
                <article key={group.state} className="acf-card" aria-label={`${group.state} tickets`}>
                  <div className="acf-card__header">
                    <h2 className="acf-h2">{group.state.replace("_", " ").toUpperCase()} ({group.tickets.length})</h2>
                  </div>
                  <div className="acf-list">
                    {group.tickets.map((t) => (
                      <div key={t.path} className="acf-row">
                        <div className="acf-row__meta">
                          <div className="acf-row__title">
                            <span className="acf-mono">{t.id}</span>
                            <span>{t.title}</span>
                          </div>
                          <span className="acf-mono acf-muted">
                            scope: {t.context || "—"} · repo: {t.repo || repoPath} · model: {t.model || "charter default"} · budget: {t.budget || "unmetered"}
                          </span>
                        </div>
                        {t.state !== "done" ? (
                          <button type="button" className="acf-btn acf-btn--primary" disabled={busy || !clientReady} onClick={() => void handleStartTicket(t)}>
                            START TICKET
                          </button>
                        ) : null}
                      </div>
                    ))}
                  </div>
                </article>
              ))}
            </div>
          )}
        </>
      )}
    </section>
  );
}
