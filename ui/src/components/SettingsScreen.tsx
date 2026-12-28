import { useCallback, useEffect, useState } from "react";
import {
  fetchAuditEvents,
  formatEngineKind,
  formatMemoryBytes,
  type AuditEvent,
  type EngineDetails,
} from "../api/client";
import { FieldLabel } from "./HelpTooltip";

export interface SettingsScreenProps {
  engine: EngineDetails;
  onRefreshEngine: () => void;
}

const AUDIT_KINDS = [
  "",
  "session.start",
  "session.stop",
  "session.recover",
  "broker.decision",
  "acf.status_flip",
  "snapshot.restore",
  "shared_account.warning",
];

export function SettingsScreen({ engine, onRefreshEngine }: SettingsScreenProps) {
  const [events, setEvents] = useState<AuditEvent[]>([]);
  const [clientFilter, setClientFilter] = useState("");
  const [kindFilter, setKindFilter] = useState("");
  const [auditError, setAuditError] = useState<string | null>(null);
  const [loadingAudit, setLoadingAudit] = useState(false);

  const loadAudit = useCallback(async () => {
    setLoadingAudit(true);
    setAuditError(null);
    try {
      const list = await fetchAuditEvents({
        clientId: clientFilter,
        kind: kindFilter,
        limit: 100,
      });
      setEvents(list);
    } catch (err) {
      setAuditError(err instanceof Error ? err.message : "Failed to load audit log");
    } finally {
      setLoadingAudit(false);
    }
  }, [clientFilter, kindFilter]);

  useEffect(() => {
    void loadAudit();
  }, [loadAudit]);

  const statusBadge =
    engine.status.status === "available"
      ? { cls: "acf-status-badge--running", label: "AVAILABLE" }
      : engine.status.status === "refused"
        ? { cls: "acf-status-badge--error", label: "REFUSED" }
        : engine.status.status === "loading"
          ? { cls: "acf-status-badge--idle", label: "CHECKING" }
          : { cls: "acf-status-badge--error", label: "UNAVAILABLE" };

  return (
    <section aria-label="Settings and audit log" data-testid="settings-screen">
      <header className="acf-header" style={{ marginBottom: "16px" }}>
        <h1 className="acf-h1">
          FACTORY <span className="acf-h1__mark">SETTINGS</span>
        </h1>
        <div className="acf-toolbar">
          <button type="button" className="acf-btn" onClick={onRefreshEngine}>
            RE-CHECK ENGINE
          </button>
        </div>
      </header>

      <div className="acf-grid" style={{ marginBottom: "16px" }}>
        {/* Discovered container engine */}
        <article className="acf-card" aria-label="Discovered engine">
          <div className="acf-card__header">
            <h2 className="acf-h2">Container Engine</h2>
            <span className={`acf-status-badge ${statusBadge.cls}`} data-testid="engine-status-badge">
              {statusBadge.label}
            </span>
          </div>
          {engine.status.status !== "available" ? (
            <p className="acf-mono acf-muted">
              {engine.status.detail ?? "No supported container engine detected."}
            </p>
          ) : (
            <div className="acf-kv-grid">
              <div className="acf-kv">
                <span className="acf-kv__label">Engine</span>
                <span className="acf-kv__value">{formatEngineKind(engine.kind)}</span>
              </div>
              <div className="acf-kv">
                <span className="acf-kv__label">Version</span>
                <span className="acf-kv__value">{engine.version || "Unknown"}</span>
              </div>
              <div className="acf-kv">
                <span className="acf-kv__label">Memory</span>
                <span className="acf-kv__value">{formatMemoryBytes(engine.totalMemoryBytes)}</span>
              </div>
              <div className="acf-kv">
                <span className="acf-kv__label">Platform</span>
                <span className="acf-kv__value">
                  {engine.os && engine.arch ? `${engine.os}/${engine.arch}` : "Unknown"}
                </span>
              </div>
              <div className="acf-kv" style={{ gridColumn: "1 / -1" }}>
                <span className="acf-kv__label">Socket Path</span>
                <span className="acf-kv__value">{engine.socketPath || "Default"}</span>
              </div>
            </div>
          )}
        </article>

        {/* Default caps */}
        <article className="acf-card" aria-label="Default resource caps">
          <div className="acf-card__header">
            <h2 className="acf-h2">Default Resource Caps</h2>
            <span className="acf-status-badge acf-status-badge--idle">ENFORCED</span>
          </div>
          <div className="acf-kv-grid">
            <div className="acf-kv">
              <span className="acf-kv__label">Session Memory</span>
              <span className="acf-kv__value">{engine.defaults.memory_mb} MB</span>
            </div>
            <div className="acf-kv">
              <span className="acf-kv__label">Service Memory</span>
              <span className="acf-kv__value">{engine.defaults.service_memory_mb} MB</span>
            </div>
            <div className="acf-kv">
              <span className="acf-kv__label">CPUs</span>
              <span className="acf-kv__value">{engine.defaults.cpus}</span>
            </div>
            <div className="acf-kv">
              <span className="acf-kv__label">PIDs Limit</span>
              <span className="acf-kv__value">{engine.defaults.pids}</span>
            </div>
            <div className="acf-kv">
              <span className="acf-kv__label">Max Concurrent Sessions</span>
              <span className="acf-kv__value">{engine.defaults.max_concurrent_sessions}</span>
            </div>
          </div>
        </article>
      </div>

      {/* Read-only Audit table (deferred from T-16) */}
      <article className="acf-card" aria-label="Audit log (read-only)" data-testid="audit-table-card">
        <div className="acf-card__header">
          <h2 className="acf-h2">Audit Log (Read-Only)</h2>
          <span className="acf-status-badge acf-status-badge--running">APPEND-ONLY</span>
        </div>

        <div className="acf-form-grid">
          <div className="acf-field">
            <FieldLabel
              htmlFor="audit-filter-client"
              label="Filter Client ID"
              help="Limit audit events to a single client ID (e.g. acme), or leave empty to view all clients."
            />
            <input
              id="audit-filter-client"
              className="acf-input"
              value={clientFilter}
              onChange={(e) => setClientFilter(e.target.value)}
              placeholder="all clients"
            />
          </div>
          <div className="acf-field">
            <FieldLabel
              htmlFor="audit-filter-kind"
              label="Filter Event Kind"
              help="Filter the append-only audit log to a specific event category such as session starts or git broker decisions."
            />
            <select
              id="audit-filter-kind"
              className="acf-select"
              value={kindFilter}
              onChange={(e) => setKindFilter(e.target.value)}
            >
              {AUDIT_KINDS.map((k) => (
                <option key={k || "all"} value={k}>
                  {k || "All event kinds"}
                </option>
              ))}
            </select>
          </div>
          <div className="acf-field" style={{ justifyContent: "flex-end" }}>
            <button type="button" className="acf-btn" onClick={() => void loadAudit()} disabled={loadingAudit}>
              {loadingAudit ? "LOADING…" : "REFRESH AUDIT"}
            </button>
          </div>
        </div>

        {auditError ? (
          <div className="acf-banner acf-banner--error" role="alert">
            <span>{auditError}</span>
          </div>
        ) : null}

        <div className="acf-table-wrap">
          <table className="acf-table" aria-label="Audit events">
            <thead>
              <tr>
                <th scope="col">ID</th>
                <th scope="col">Timestamp</th>
                <th scope="col">Kind</th>
                <th scope="col">Client</th>
                <th scope="col">Session</th>
                <th scope="col">Actor</th>
                <th scope="col">Summary</th>
              </tr>
            </thead>
            <tbody>
              {events.length === 0 ? (
                <tr>
                  <td colSpan={7} className="acf-muted">
                    No audit events recorded.
                  </td>
                </tr>
              ) : (
                events.map((ev) => (
                  <tr key={ev.id}>
                    <td>{ev.id}</td>
                    <td>{ev.ts}</td>
                    <td>
                      <span className="acf-status-badge acf-status-badge--idle">{ev.kind}</span>
                    </td>
                    <td>{ev.client_id || "—"}</td>
                    <td>{ev.session_id || "—"}</td>
                    <td>{ev.actor || "—"}</td>
                    <td>{ev.summary}</td>
                  </tr>
                ))
              )}
            </tbody>
          </table>
        </div>
      </article>
    </section>
  );
}
