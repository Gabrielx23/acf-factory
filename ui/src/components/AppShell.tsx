import type { ReactNode } from "react";
import type { ClientSummary, EngineStatus } from "../sessions/types";

export type NavSection =
  | "overview"
  | "sessions"
  | "projects"
  | "knowledge"
  | "decisions"
  | "blueprints"
  | "pipelines"
  | "settings";

export interface AppShellProps {
  activeNav: NavSection;
  onSelectNav: (section: NavSection) => void;
  clients: readonly ClientSummary[];
  onCreateClient?: () => void;
  onSelectClient?: (clientId: string) => void;
  activeSessionsCount: number;
  engineStatus: EngineStatus;
  children: ReactNode;
}

const NAV_ITEMS: ReadonlyArray<{ id: NavSection; label: string }> = [
  { id: "overview", label: "Overview" },
  { id: "sessions", label: "Sessions" },
  { id: "projects", label: "Projects and repos" },
  { id: "knowledge", label: "Knowledge" },
  { id: "decisions", label: "Decisions" },
  { id: "blueprints", label: "Blueprints" },
  { id: "pipelines", label: "Pipelines and reviews" },
  { id: "settings", label: "Settings" },
];

function NavIcon({ id }: { id: NavSection }) {
  switch (id) {
    case "overview":
      return (
        <svg className="acf-nav-icon" aria-hidden="true" viewBox="0 0 20 20" width="18" height="18" fill="none" stroke="currentColor" strokeWidth="1.75">
          <rect x="2" y="2" width="6" height="6" />
          <rect x="12" y="2" width="6" height="6" />
          <rect x="2" y="12" width="6" height="6" />
          <rect x="12" y="12" width="6" height="6" />
        </svg>
      );
    case "sessions":
      return (
        <svg className="acf-nav-icon" aria-hidden="true" viewBox="0 0 20 20" width="18" height="18" fill="none" stroke="currentColor" strokeWidth="1.75">
          <rect x="2" y="3" width="16" height="14" />
          <path d="M6 8 L9 10.5 L6 13 M11 13 H14" />
        </svg>
      );
    case "projects":
      return (
        <svg className="acf-nav-icon" aria-hidden="true" viewBox="0 0 20 20" width="18" height="18" fill="none" stroke="currentColor" strokeWidth="1.75">
          <path d="M2 4 H8 L10 6 H18 V16 H2 Z" />
        </svg>
      );
    case "knowledge":
    case "decisions":
    case "blueprints":
      return (
        <svg className="acf-nav-icon" aria-hidden="true" viewBox="0 0 20 20" width="18" height="18" fill="none" stroke="currentColor" strokeWidth="1.75">
          <rect x="3" y="2" width="14" height="16" />
          <path d="M7 7 H13 M7 10 H13 M7 13 H11" />
        </svg>
      );
    case "pipelines":
      return (
        <svg className="acf-nav-icon" aria-hidden="true" viewBox="0 0 20 20" width="18" height="18" fill="none" stroke="currentColor" strokeWidth="1.75">
          <rect x="2" y="8" width="4" height="4" />
          <rect x="14" y="3" width="4" height="4" />
          <rect x="14" y="13" width="4" height="4" />
          <path d="M6 10 H10 V5 H14 M10 10 V15 H14" />
        </svg>
      );
    case "settings":
      return (
        <svg className="acf-nav-icon" aria-hidden="true" viewBox="0 0 20 20" width="18" height="18" fill="none" stroke="currentColor" strokeWidth="1.75">
          <path d="M3 5 H17 M3 10 H17 M3 15 H17" />
          <rect x="6" y="3" width="3" height="4" fill="currentColor" />
          <rect x="11" y="8" width="3" height="4" fill="currentColor" />
          <rect x="7" y="13" width="3" height="4" fill="currentColor" />
        </svg>
      );
  }
}

export function AppShell({
  activeNav,
  onSelectNav,
  clients,
  onCreateClient,
  onSelectClient,
  activeSessionsCount,
  engineStatus,
  children,
}: AppShellProps) {
  const engineLabel =
    engineStatus.status === "available"
      ? `${engineStatus.engineName ?? "Container engine"} · running`
      : engineStatus.status === "loading"
        ? "Checking engine…"
        : "Engine unavailable";

  return (
    <div className="acf-shell">
      <nav className="acf-sidebar" aria-label="Factory">
        <div className="acf-sidebar__brand">
          <svg aria-hidden="true" viewBox="0 0 28 28" height="28" width="28">
            <rect strokeWidth="1.5" stroke="#FFD600" fill="none" rx="0" height="26" width="26" y="1" x="1" />
            <path strokeWidth="1.75" stroke="#FFD600" fill="none" d="M9 19 L19 9 M12 9 H19 V16" />
          </svg>
          <div className="acf-sidebar__brand-text">
            <span className="acf-sidebar__title">ACF Factory</span>
            <span className="acf-sidebar__sub">ACF v0.2.5 · local</span>
          </div>
        </div>

        <div className="acf-sidebar__section acf-sidebar__clients">
          <span className="acf-sidebar__heading">Clients</span>
          {clients.length === 0 ? (
            <span className="acf-client-sub acf-sidebar__empty">
              No clients configured
            </span>
          ) : (
            clients.map((c) =>
              onSelectClient ? (
                <button
                  key={c.id}
                  type="button"
                  className="acf-client-row acf-client-row--btn"
                  title={c.name}
                  onClick={() => onSelectClient(c.id)}
                >
                  <span className="acf-swatch" style={{ backgroundColor: c.color }} aria-hidden="true" />
                  <div className="acf-client-meta">
                    <span className="acf-client-name">{c.name}</span>
                    <span className="acf-client-sub">
                      {c.harness} · {c.accountLabel}
                    </span>
                  </div>
                  <span className="acf-client-count">{c.activeSessions}</span>
                </button>
              ) : (
                <div key={c.id} className="acf-client-row" title={c.name}>
                  <span className="acf-swatch" style={{ backgroundColor: c.color }} aria-hidden="true" />
                  <div className="acf-client-meta">
                    <span className="acf-client-name">{c.name}</span>
                    <span className="acf-client-sub">
                      {c.harness} · {c.accountLabel}
                    </span>
                  </div>
                  <span className="acf-client-count">{c.activeSessions}</span>
                </div>
              ),
            )
          )}
          {onCreateClient ? (
            <button
              type="button"
              className="acf-sidebar__new-btn"
              aria-label="New client"
              title="New client"
              onClick={onCreateClient}
            >
              <span aria-hidden="true">+</span>
              <span className="acf-sidebar__new-label">NEW CLIENT</span>
            </button>
          ) : null}
        </div>

        <div className="acf-sidebar__section">
          <span className="acf-sidebar__heading">Factory</span>
          {NAV_ITEMS.map((item) => {
            const isActive = activeNav === item.id;
            const badge = item.id === "sessions" ? String(activeSessionsCount) : "";
            return (
              <button
                key={item.id}
                type="button"
                className={`acf-nav-item${isActive ? " acf-nav-item--active" : ""}`}
                aria-current={isActive ? "page" : undefined}
                aria-label={item.label}
                title={item.label}
                onClick={() => onSelectNav(item.id)}
              >
                <NavIcon id={item.id} />
                <span className="acf-nav-label">{item.label}</span>
                {badge ? <span className="acf-nav-badge">{badge}</span> : null}
              </button>
            );
          })}
        </div>

        <div className="acf-engine-box" aria-live="polite">
          <span className="acf-engine-status">{engineLabel}</span>
          <span className="acf-engine-sub">
            {engineStatus.detail ?? `${activeSessionsCount} active sessions`}
          </span>
        </div>
      </nav>

      <main className="acf-main">{children}</main>
    </div>
  );
}
