import { useState } from "react";
import type { InboxItem } from "../api/acf";
import type { BlockedHostEvent, ClientRecord, PendingGitWrite } from "../api/client";
import type { SessionInfo } from "../sessions/types";
import { HelpTooltip } from "./HelpTooltip";

export interface OverviewScreenProps {
  clients: readonly ClientRecord[];
  sessions: readonly SessionInfo[];
  pendingWrites: readonly PendingGitWrite[];
  blockedHosts: readonly BlockedHostEvent[];
  inboxItems?: readonly InboxItem[];
  onJumpInboxItem?: (item: InboxItem) => void;
  onJumpSession: (sessionId: string) => void;
  onStartSession?: (input: { client_id: string; harness?: "claude" | "agy"; ticket_id?: string }) => Promise<unknown>;
  onStopSession: (sessionId: string) => Promise<void>;
  onRestartSession?: (sessionId: string) => Promise<unknown>;
  onDecideWrite: (id: string, decision: "approve" | "deny") => Promise<void>;
  onSelectClient: (clientId: string) => void;
  onCreateClient?: () => void;
  onRefresh: () => void;
}

const SESSION_BADGE_LABELS: Record<SessionInfo["status"], string> = {
  running: "RUNNING",
  needs_input: "NEEDS INPUT",
  idle: "IDLE",
  stopped: "STOPPED",
  lost: "LOST",
  error: "ERROR",
};

export function OverviewScreen({
  clients,
  sessions,
  pendingWrites,
  blockedHosts,
  inboxItems = [],
  onJumpInboxItem,
  onJumpSession,
  onStartSession,
  onStopSession,
  onRestartSession,
  onDecideWrite,
  onSelectClient,
  onCreateClient,
  onRefresh,
}: OverviewScreenProps) {
  const [busyId, setBusyId] = useState<string | null>(null);
  const [actionError, setActionError] = useState<string | null>(null);
  const [quickClientId, setQuickClientId] = useState<string>(clients[0]?.profile.id ?? "");
  const [quickTicket, setQuickTicket] = useState<string>("");

  const brokenClients = clients.filter((c) => c.broken);
  const activeSessions = sessions.filter((s) => s.status !== "stopped");

  const handleStop = async (sessionId: string) => {
    setBusyId(`stop:${sessionId}`);
    setActionError(null);
    try {
      await onStopSession(sessionId);
    } catch (err) {
      setActionError(err instanceof Error ? err.message : "Failed to stop session");
    } finally {
      setBusyId(null);
    }
  };

  const handleRestart = async (sessionId: string) => {
    if (!onRestartSession) return;
    setBusyId(`restart:${sessionId}`);
    setActionError(null);
    try {
      await onRestartSession(sessionId);
    } catch (err) {
      setActionError(err instanceof Error ? err.message : "Failed to restart session");
    } finally {
      setBusyId(null);
    }
  };

  const handleQuickStart = async (e: React.FormEvent) => {
    e.preventDefault();
    const targetClient = quickClientId || clients.find((c) => !c.broken)?.profile.id || "";
    if (!onStartSession || !targetClient) return;
    setBusyId("start");
    setActionError(null);
    try {
      await onStartSession({ client_id: targetClient, ticket_id: quickTicket.trim() || undefined });
      setQuickTicket("");
    } catch (err) {
      setActionError(err instanceof Error ? err.message : "Failed to start session");
    } finally {
      setBusyId(null);
    }
  };

  const handleWriteDecision = async (id: string, decision: "approve" | "deny") => {
    setBusyId(`write:${id}`);
    setActionError(null);
    try {
      await onDecideWrite(id, decision);
    } catch (err) {
      setActionError(err instanceof Error ? err.message : `Failed to ${decision} git write`);
    } finally {
      setBusyId(null);
    }
  };

  return (
    <section aria-label="Overview" data-testid="overview-screen">
      <header className="acf-header" style={{ marginBottom: "16px" }}>
        <h1 className="acf-h1">
          FACTORY <span className="acf-h1__mark">OVERVIEW</span>
        </h1>
        <div className="acf-toolbar">
          {onStartSession && clients.some((c) => !c.broken) ? (
            <form className="acf-toolbar" onSubmit={(e) => void handleQuickStart(e)} aria-label="Start session">
              <span className="acf-inline-control">
                <select
                  className="acf-select"
                  aria-label="Session client"
                  value={quickClientId || clients.find((c) => !c.broken)?.profile.id || ""}
                  onChange={(e) => setQuickClientId(e.target.value)}
                >
                  {clients.filter((c) => !c.broken).map((c) => (
                    <option key={c.profile.id} value={c.profile.id}>{c.profile.name}</option>
                  ))}
                </select>
                <HelpTooltip label="Session client" text="Choose which ready client profile to launch a new isolated session container for." />
              </span>
              <span className="acf-inline-control">
                <input
                  className="acf-input"
                  aria-label="Ticket ID"
                  placeholder="ticket (optional)"
                  value={quickTicket}
                  onChange={(e) => setQuickTicket(e.target.value)}
                />
                <HelpTooltip label="Ticket ID" text="Optional ticket label displayed on the session pane frame (e.g. T-18)." />
              </span>
              <button type="submit" className="acf-btn acf-btn--primary" disabled={busyId === "start"}>
                START SESSION
              </button>
            </form>
          ) : null}
          <button type="button" className="acf-btn" onClick={onRefresh}>
            REFRESH
          </button>
        </div>
      </header>

      {actionError ? (
        <div className="acf-banner acf-banner--error" role="alert" style={{ marginBottom: "16px" }}>
          <span>{actionError}</span>
        </div>
      ) : null}

      <div className="acf-grid">
        {/* Waiting on you inbox (T-33) */}
        <article className="acf-card" aria-label="Waiting on you" data-testid="waiting-on-you-card">
          <div className="acf-card__header">
            <h2 className="acf-h2">Waiting on You ({inboxItems.length})</h2>
            <span className={`acf-status-badge ${inboxItems.length > 0 ? "acf-status-badge--needs_input" : "acf-status-badge--idle"}`}>
              {inboxItems.length > 0 ? "ACTION NEEDED" : "CLEAR"}
            </span>
          </div>
          {inboxItems.length === 0 ? (
            <p className="acf-muted">Nothing waiting for human review across clients.</p>
          ) : (
            <div className="acf-list">
              {inboxItems.slice(0, 12).map((item) => (
                <div key={item.id} className="acf-row">
                  <div className="acf-row__meta">
                    <div className="acf-row__title">
                      <span className={`acf-status-badge ${item.severity === "blocked" ? "acf-status-badge--error" : "acf-status-badge--needs_input"}`}>
                        {item.category.replace("_", " ").toUpperCase()}
                      </span>
                      <span>{item.summary}</span>
                    </div>
                    <span className="acf-mono acf-muted">{item.client_id}{item.repo_path ? ` · ${item.repo_path}` : ""}</span>
                  </div>
                  {onJumpInboxItem ? (
                    <button type="button" className="acf-btn" onClick={() => onJumpInboxItem(item)}>OPEN</button>
                  ) : null}
                </div>
              ))}
            </div>
          )}
        </article>

        {/* Clients */}
        <article className="acf-card" aria-label="Clients">
          <div className="acf-card__header">
            <h2 className="acf-h2">Clients ({clients.length})</h2>
            <div className="acf-toolbar">
              <span className="acf-status-badge acf-status-badge--idle">
                {brokenClients.length > 0 ? `${brokenClients.length} BROKEN` : "ALL READY"}
              </span>
              {onCreateClient ? (
                <button type="button" className="acf-btn" onClick={onCreateClient}>
                  NEW CLIENT
                </button>
              ) : null}
            </div>
          </div>
          {clients.length === 0 ? (
            <div style={{ display: "flex", flexDirection: "column", gap: "10px", alignItems: "flex-start" }}>
              <p className="acf-muted">No client profiles configured yet.</p>
              {onCreateClient ? (
                <button type="button" className="acf-btn acf-btn--primary" onClick={onCreateClient}>
                  CREATE CLIENT PROFILE
                </button>
              ) : null}
            </div>
          ) : (
            <div className="acf-list">
              {clients.map((rec) => {
                const count = activeSessions.filter((s) => s.clientId === rec.profile.id).length;
                return (
                  <div key={rec.profile.id} className="acf-row">
                    <div className="acf-row__meta">
                      <div className="acf-row__title">
                        <span
                          className="acf-swatch"
                          style={{ backgroundColor: rec.profile.color || "#FFD600" }}
                          aria-hidden="true"
                        />
                        <span>{rec.profile.name}</span>
                        <span
                          className={`acf-status-badge ${rec.broken ? "acf-status-badge--error" : "acf-status-badge--running"}`}
                        >
                          {rec.broken ? "BROKEN" : "READY"}
                        </span>
                      </div>
                      <span className="acf-mono acf-muted">
                        {rec.profile.id} · {rec.profile.default_harness} · {count} active
                      </span>
                    </div>
                    <button
                      type="button"
                      className="acf-btn"
                      onClick={() => onSelectClient(rec.profile.id)}
                    >
                      MANAGE
                    </button>
                  </div>
                );
              })}
            </div>
          )}
        </article>

        {/* Running sessions */}
        <article className="acf-card" aria-label="Running sessions">
          <div className="acf-card__header">
            <h2 className="acf-h2">Running Sessions ({activeSessions.length})</h2>
            <span className="acf-status-badge acf-status-badge--running">LIVE</span>
          </div>
          {activeSessions.length === 0 ? (
            <p className="acf-muted">No running sessions.</p>
          ) : (
            <div className="acf-list">
              {activeSessions.map((sess) => (
                <div key={sess.id} className="acf-row" data-testid={`overview-session-${sess.id}`}>
                  <div className="acf-row__meta">
                    <div className="acf-row__title">
                      <span
                        className="acf-swatch"
                        style={{ backgroundColor: sess.clientColor || "#FFD600" }}
                        aria-hidden="true"
                      />
                      <span>{sess.clientName}</span>
                      <span className={`acf-status-badge acf-status-badge--${sess.status}`}>
                        {SESSION_BADGE_LABELS[sess.status]}
                      </span>
                    </div>
                    <span className="acf-mono acf-muted">
                      {sess.harness} · {sess.ticket} · {sess.repoName}
                    </span>
                  </div>
                  <div className="acf-toolbar">
                    {sess.status === "lost" && onRestartSession ? (
                      <button
                        type="button"
                        className="acf-btn acf-btn--primary"
                        aria-label={`Restart ${sess.clientName} ${sess.ticket}`}
                        disabled={busyId === `restart:${sess.id}`}
                        onClick={() => void handleRestart(sess.id)}
                      >
                        RESTART
                      </button>
                    ) : (
                      <button
                        type="button"
                        className="acf-btn acf-btn--primary"
                        aria-label={`Jump to ${sess.clientName} ${sess.ticket}`}
                        onClick={() => onJumpSession(sess.id)}
                      >
                        JUMP
                      </button>
                    )}
                    <button
                      type="button"
                      className="acf-btn acf-btn--danger"
                      aria-label={`Stop ${sess.clientName} ${sess.ticket}`}
                      disabled={busyId === `stop:${sess.id}`}
                      onClick={() => void handleStop(sess.id)}
                    >
                      STOP
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </article>

        {/* Pending git writes */}
        <article className="acf-card" aria-label="Pending git writes">
          <div className="acf-card__header">
            <h2 className="acf-h2">Pending Git Writes ({pendingWrites.length})</h2>
            <span
              className={`acf-status-badge ${pendingWrites.length > 0 ? "acf-status-badge--needs_input" : "acf-status-badge--idle"}`}
            >
              {pendingWrites.length > 0 ? "APPROVAL NEEDED" : "CLEAR"}
            </span>
          </div>
          {pendingWrites.length === 0 ? (
            <p className="acf-muted">No pending git write approvals.</p>
          ) : (
            <div className="acf-list">
              {pendingWrites.map((req) => (
                <div key={req.id} className="acf-row" data-testid={`pending-write-${req.id}`}>
                  <div className="acf-row__meta">
                    <div className="acf-row__title">
                      <span className="acf-mono">{req.client_id}</span>
                      <span className="acf-status-badge acf-status-badge--needs_input">PENDING</span>
                    </div>
                    <span className="acf-mono">{req.command}</span>
                    <span className="acf-mono acf-muted">
                      branch {req.target_branch || "default"} · {req.files} files (+{req.insertions}/-{req.deletions})
                    </span>
                  </div>
                  <div className="acf-toolbar">
                    <button
                      type="button"
                      className="acf-btn acf-btn--primary"
                      aria-label={`Approve git write ${req.id}`}
                      disabled={busyId === `write:${req.id}`}
                      onClick={() => void handleWriteDecision(req.id, "approve")}
                    >
                      APPROVE
                    </button>
                    <button
                      type="button"
                      className="acf-btn acf-btn--danger"
                      aria-label={`Deny git write ${req.id}`}
                      disabled={busyId === `write:${req.id}`}
                      onClick={() => void handleWriteDecision(req.id, "deny")}
                    >
                      DENY
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}
        </article>

        {/* Broken profiles & Blocked hosts */}
        <article className="acf-card" aria-label="Alerts and blocked hosts">
          <div className="acf-card__header">
            <h2 className="acf-h2">Broken Profiles &amp; Blocked Hosts</h2>
            <span
              className={`acf-status-badge ${brokenClients.length > 0 || blockedHosts.length > 0 ? "acf-status-badge--error" : "acf-status-badge--idle"}`}
            >
              {brokenClients.length + blockedHosts.length > 0 ? "ATTENTION" : "CLEAN"}
            </span>
          </div>

          {brokenClients.length === 0 ? (
            <p className="acf-muted">No broken client profiles.</p>
          ) : (
            <div className="acf-list">
              {brokenClients.map((rec) => (
                <div key={`broken-${rec.profile.id}`} className="acf-row">
                  <div className="acf-row__meta">
                    <div className="acf-row__title">
                      <span>{rec.profile.name}</span>
                      <span className="acf-status-badge acf-status-badge--error">BROKEN</span>
                    </div>
                    <span className="acf-mono acf-muted">
                      {rec.broken_reason ?? "Invalid profile configuration"}
                    </span>
                  </div>
                  <button
                    type="button"
                    className="acf-btn"
                    onClick={() => onSelectClient(rec.profile.id)}
                  >
                    INSPECT
                  </button>
                </div>
              ))}
            </div>
          )}

          <div className="acf-card__header" style={{ marginTop: "8px" }}>
            <h3 className="acf-h2" style={{ fontSize: "13px" }}>
              Blocked Egress Hosts ({blockedHosts.length})
            </h3>
          </div>
          {blockedHosts.length === 0 ? (
            <p className="acf-muted">No blocked hosts recorded.</p>
          ) : (
            <div className="acf-list">
              {blockedHosts.map((ev, idx) => (
                <div key={`${ev.client_id}-${ev.target}-${idx}`} className="acf-row">
                  <div className="acf-row__meta">
                    <div className="acf-row__title">
                      <span className="acf-mono">{ev.target}</span>
                      <span className="acf-status-badge acf-status-badge--error">BLOCKED</span>
                    </div>
                    <span className="acf-mono acf-muted">
                      {ev.client_id} · {ev.reason}
                    </span>
                  </div>
                </div>
              ))}
            </div>
          )}
        </article>
      </div>
    </section>
  );
}
