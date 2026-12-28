import { useEffect, useMemo, useRef, useState } from "react";
import {
  createTicketWorktree,
  deleteClientSecret,
  fetchClientSecrets,
  listRootSubfolders,
  pickHostFolder,
  saveClientProfile,
  setClientSecret,
  triggerClientLogin,
  type ClientProfile,
  type ClientRecord,
  type ProjectSpec,
  type ServiceSpec,
  type SharedAccountWarning,
  type StartSessionInput,
  type SubfoldersResponse,
} from "../api/client";
import { FieldLabel, HelpTooltip } from "./HelpTooltip";

export interface ClientScreenProps {
  clients: readonly ClientRecord[];
  selectedClientId: string | null;
  onSelectClientId: (clientId: string | null) => void;
  onClientsChanged: (preferredClientId?: string) => Promise<void> | void;
  onDeleteClient?: (clientId: string) => Promise<void>;
  onStartSession?: (input: StartSessionInput) => Promise<unknown>;
  onJumpSession: (sessionId: string) => void;
}

const DEFAULT_ALLOWLISTS: Record<"claude" | "agy", string[]> = {
  claude: [
    "api.anthropic.com:443",
    "claude.ai:443",
    "claude.com:443",
    "platform.claude.com:443",
  ],
  agy: [
    "accounts.google.com:443",
    "oauth2.googleapis.com:443",
    "antigravity.google:443",
    "www.googleapis.com:443",
    "cloudcode-pa.googleapis.com:443",
    "daily-cloudcode-pa.googleapis.com:443",
    "aicode.googleapis.com:443",
  ],
};

const DEFAULT_BASE_IMAGE = "acf-factory-harness:local";

function normalizeHexColor(raw?: string): string {
  const trimmed = (raw ?? "").trim();
  if (/^#[0-9a-fA-F]{6}$/.test(trimmed)) {
    return trimmed.toUpperCase();
  }
  return "#FFD600";
}

function slugifyClientId(name: string): string {
  return name
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 63);
}

function hydrateProfile(record: ClientRecord | null): ClientProfile {
  const next = record ? structuredClone(record.profile) : emptyProfile();
  next.login_volumes = next.login_volumes ?? {};
  return next;
}

function emptyProfile(): ClientProfile {
  return {
    id: "",
    name: "",
    color: "#FFD600",
    root: "",
    projects: [],
    default_harness: "claude",
    default_base_image: DEFAULT_BASE_IMAGE,
    login_volumes: {},
    limits: {
      memory_mb: 2048,
      service_memory_mb: 512,
      cpus: 2,
      pids: 512,
    },
    allowlist: [...DEFAULT_ALLOWLISTS.claude],
    git_policy: {
      ssh_host_alias: "",
      gh_config_dir: "",
      auto_approve_ticket_push: false,
      require_blind_review: true,
    },
  };
}

export function ClientScreen({
  clients,
  selectedClientId,
  onSelectClientId,
  onClientsChanged,
  onDeleteClient,
  onStartSession,
  onJumpSession,
}: ClientScreenProps) {
  const selectedRecord = useMemo(
    () => clients.find((c) => c.profile.id === selectedClientId) ?? null,
    [clients, selectedClientId],
  );

  const isNew = selectedClientId === null;
  const [draft, setDraft] = useState<ClientProfile>(() => hydrateProfile(selectedRecord));
  const [allowlistText, setAllowlistText] = useState<string>(() =>
    (selectedRecord?.profile.allowlist ?? emptyProfile().allowlist).join("\n"),
  );
  const [hostPortsText, setHostPortsText] = useState<string>(() =>
    (selectedRecord?.profile.dependencies?.host_ports ?? []).join(", "),
  );
  const [externalTCPText, setExternalTCPText] = useState<string>(() =>
    (selectedRecord?.profile.dependencies?.external_tcp ?? []).join("\n"),
  );
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [idManuallyEdited, setIdManuallyEdited] = useState(false);
  const [allowlistManuallyEdited, setAllowlistManuallyEdited] = useState(false);
  const [pickingTarget, setPickingTarget] = useState<"root" | "gh-config" | null>(null);
  const [scanningSubfolders, setScanningSubfolders] = useState(false);
  const [discoveredSubfolders, setDiscoveredSubfolders] = useState<SubfoldersResponse | null>(null);
  const [scanError, setScanError] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [feedback, setFeedback] = useState<{ kind: "ok" | "error"; text: string } | null>(null);
  const [confirmDelete, setConfirmDelete] = useState(false);

  const [secretNames, setSecretNames] = useState<string[]>([]);
  const [newSecretName, setNewSecretName] = useState("");
  const [newSecretValue, setNewSecretValue] = useState("");
  const [secretStatus, setSecretStatus] = useState<{ kind: "ok" | "error"; text: string } | null>(null);

  const [loginHarness, setLoginHarness] = useState<"claude" | "agy">("claude");
  const [sharedWarning, setSharedWarning] = useState<SharedAccountWarning | null>(null);
  const [startedLoginSessionId, setStartedLoginSessionId] = useState<string | null>(null);

  const [wtRepo, setWtRepo] = useState("");
  const [wtTicket, setWtTicket] = useState("");
  const [wtBranch, setWtBranch] = useState("");
  const [wtStatus, setWtStatus] = useState<{ kind: "ok" | "error"; text: string } | null>(null);
  const prevClientIdRef = useRef<string | null>(selectedClientId);
  const preserveFeedbackForIdRef = useRef<string | null>(null);
  const displayNameRef = useRef<HTMLInputElement | null>(null);
  const formRef = useRef<HTMLFormElement | null>(null);

  const handleNewClient = () => {
    onSelectClientId(null);
    const next = emptyProfile();
    setDraft(next);
    setAllowlistText(DEFAULT_ALLOWLISTS.claude.join("\n"));
    setHostPortsText("");
    setExternalTCPText("");
    setShowAdvanced(false);
    setIdManuallyEdited(false);
    setAllowlistManuallyEdited(false);
    setDiscoveredSubfolders(null);
    setScanError(null);
    setFeedback(null);
    setConfirmDelete(false);
    queueMicrotask(() => {
      displayNameRef.current?.focus();
      if (typeof formRef.current?.scrollIntoView === "function") {
        formRef.current.scrollIntoView({ behavior: "smooth", block: "nearest" });
      }
    });
  };

  useEffect(() => {
    const next = hydrateProfile(selectedRecord);
    setDraft(next);
    setAllowlistText((next.allowlist ?? []).join("\n"));
    setHostPortsText((next.dependencies?.host_ports ?? []).join(", "));
    setExternalTCPText((next.dependencies?.external_tcp ?? []).join("\n"));
    setLoginHarness(next.default_harness || "claude");
    const firstGit = (next.projects ?? []).find((p) => p.kind === "git");
    setWtRepo(firstGit?.path ?? "");
    setSecretNames(next.secret_names ?? []);
  }, [selectedRecord, selectedClientId]);

  useEffect(() => {
    if (!selectedClientId) {
      setSecretNames([]);
      return;
    }
    let cancelled = false;
    fetchClientSecrets(selectedClientId)
      .then((names) => {
        if (!cancelled) setSecretNames(names);
      })
      .catch(() => {
        // Keep profile secret_names fallback when offline/unavailable.
      });
    return () => {
      cancelled = true;
    };
  }, [selectedClientId]);

  useEffect(() => {
    if (prevClientIdRef.current === selectedClientId) {
      return;
    }
    prevClientIdRef.current = selectedClientId;
    if (selectedClientId && preserveFeedbackForIdRef.current === selectedClientId) {
      preserveFeedbackForIdRef.current = null;
    } else {
      setFeedback(null);
    }
    setShowAdvanced(false);
    setIdManuallyEdited(false);
    setAllowlistManuallyEdited(false);
    setSharedWarning(null);
    setStartedLoginSessionId(null);
    setWtStatus(null);
    setConfirmDelete(false);
    setSecretStatus(null);
  }, [selectedClientId]);

  useEffect(() => {
    setDiscoveredSubfolders(null);
    setScanError(null);
  }, [selectedClientId, draft.root]);

  const handleBrowseFolder = async (target: "root" | "gh-config") => {
    setPickingTarget(target);
    setFeedback(null);
    try {
      const res = await pickHostFolder(target);
      if (res.cancelled || !res.path) {
        return;
      }
      if (target === "root") {
        const picked = res.path;
        const leaf = picked.split("/").filter(Boolean).pop() ?? "";
        setDraft((curr) => {
          const nextName = isNew && !curr.name.trim() && leaf ? leaf : curr.name;
          const nextId = isNew && !idManuallyEdited && !curr.id.trim() && nextName ? slugifyClientId(nextName) : curr.id;
          return { ...curr, root: picked, name: nextName, id: nextId };
        });
      } else {
        setDraft((curr) => ({
          ...curr,
          git_policy: { ...curr.git_policy, gh_config_dir: res.path },
        }));
      }
    } catch (err) {
      setFeedback({ kind: "error", text: err instanceof Error ? err.message : "Failed to open folder picker" });
    } finally {
      setPickingTarget(null);
    }
  };

  const handleScanSubfolders = async () => {
    const root = draft.root.trim();
    if (!root) {
      return;
    }
    setScanningSubfolders(true);
    setScanError(null);
    try {
      const res = await listRootSubfolders(root);
      setDiscoveredSubfolders(res);
    } catch (err) {
      setScanError(err instanceof Error ? err.message : "Failed to scan subfolders");
    } finally {
      setScanningSubfolders(false);
    }
  };

  const addDiscoveredProject = (proj: ProjectSpec) => {
    setDraft((curr) => {
      const existing = curr.projects ?? [];
      if (existing.some((p) => p.path === proj.path)) {
        return curr;
      }
      return { ...curr, projects: [...existing, proj] };
    });
  };

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    setSaving(true);
    setFeedback(null);
    try {
      const allowlist = allowlistText
        .split(/[\n,]+/)
        .map((s) => s.trim())
        .filter(Boolean);
      const hostPortTokens = hostPortsText
        .split(/[\n,]+/)
        .map((s) => s.trim())
        .filter(Boolean);
      const host_ports: number[] = [];
      for (const tok of hostPortTokens) {
        const n = Number(tok);
        if (!/^\d+$/.test(tok) || !Number.isInteger(n) || n < 1 || n > 65535) {
          setShowAdvanced(true);
          setFeedback({ kind: "error", text: `Invalid host port "${tok}": must be an integer between 1 and 65535` });
          return;
        }
        host_ports.push(n);
      }
      const external_tcp = externalTCPText
        .split(/[\n,]+/)
        .map((s) => s.trim())
        .filter(Boolean);
      const services = (draft.dependencies?.services ?? []).filter((s) => s.name.trim() && s.image.trim());
      const dependencies =
        host_ports.length > 0 || external_tcp.length > 0 || services.length > 0
          ? { host_ports, external_tcp, services }
          : undefined;
      const login_volumes: Record<string, string> = {};
      for (const [k, v] of Object.entries(draft.login_volumes ?? {})) {
        const trimmed = (v ?? "").trim();
        if (trimmed) {
          login_volumes[k] = trimmed;
        }
      }
      const saved = await saveClientProfile(
        {
          ...draft,
          id: draft.id.trim(),
          name: draft.name.trim(),
          root: draft.root.trim(),
          default_base_image: draft.default_base_image?.trim(),
          allowlist,
          login_volumes,
          dependencies,
        },
        isNew,
      );
      if (isNew) {
        preserveFeedbackForIdRef.current = saved.id;
      }
      setFeedback({ kind: "ok", text: `Saved client profile "${saved.id}"` });
      await onClientsChanged(saved.id);
      onSelectClientId(saved.id);
    } catch (err) {
      setFeedback({ kind: "error", text: err instanceof Error ? err.message : "Save failed" });
    } finally {
      setSaving(false);
    }
  };

  const handleDeleteClient = async () => {
    if (!onDeleteClient || isNew || !draft.id) return;
    setFeedback(null);
    try {
      await onDeleteClient(draft.id);
      setConfirmDelete(false);
    } catch (err) {
      setFeedback({ kind: "error", text: err instanceof Error ? err.message : "Delete failed" });
    }
  };

  const handleAddSecret = async (e: React.FormEvent) => {
    e.preventDefault();
    if (isNew || !draft.id || !newSecretName.trim()) return;
    setSecretStatus(null);
    try {
      await setClientSecret(draft.id, newSecretName.trim(), newSecretValue);
      setNewSecretName("");
      setNewSecretValue("");
      const names = await fetchClientSecrets(draft.id);
      setSecretNames(names);
      setSecretStatus({ kind: "ok", text: "Secret saved in OS keychain." });
      await onClientsChanged(draft.id);
    } catch (err) {
      setSecretStatus({ kind: "error", text: err instanceof Error ? err.message : "Failed to save secret" });
    }
  };

  const handleDeleteSecret = async (name: string) => {
    if (isNew || !draft.id) return;
    setSecretStatus(null);
    try {
      await deleteClientSecret(draft.id, name);
      const names = await fetchClientSecrets(draft.id);
      setSecretNames(names);
      setSecretStatus({ kind: "ok", text: `Deleted secret "${name}".` });
      await onClientsChanged(draft.id);
    } catch (err) {
      setSecretStatus({ kind: "error", text: err instanceof Error ? err.message : "Failed to delete secret" });
    }
  };

  const addService = () => {
    setDraft((curr) => ({
      ...curr,
      dependencies: {
        ...(curr.dependencies ?? {}),
        services: [...(curr.dependencies?.services ?? []), { name: "", image: "", persist_data: false, memory_mb: 512 }],
      },
    }));
  };

  const updateService = (idx: number, patch: Partial<ServiceSpec>) => {
    setDraft((curr) => ({
      ...curr,
      dependencies: {
        ...(curr.dependencies ?? {}),
        services: (curr.dependencies?.services ?? []).map((s, i) => (i === idx ? { ...s, ...patch } : s)),
      },
    }));
  };

  const removeService = (idx: number) => {
    setDraft((curr) => ({
      ...curr,
      dependencies: {
        ...(curr.dependencies ?? {}),
        services: (curr.dependencies?.services ?? []).filter((_, i) => i !== idx),
      },
    }));
  };

  const handleLogin = async (confirmShared: boolean) => {
    if (isNew || !draft.id) {
      return;
    }
    setFeedback(null);
    setSharedWarning(null);
    try {
      const res = await triggerClientLogin(draft.id, loginHarness, confirmShared);
      if (res.sharedWarning && !res.session) {
        setSharedWarning(res.sharedWarning);
        return;
      }
      if (res.session) {
        setStartedLoginSessionId(res.session.id);
        setFeedback({ kind: "ok", text: `Login session started (${res.session.id})` });
        await onClientsChanged();
      }
    } catch (err) {
      setFeedback({ kind: "error", text: err instanceof Error ? err.message : "Login failed" });
    }
  };

  const handleCreateWorktree = async (e: React.FormEvent) => {
    e.preventDefault();
    if (isNew || !draft.id) {
      return;
    }
    setWtStatus(null);
    try {
      const wt = await createTicketWorktree(draft.id, wtRepo, wtTicket, wtBranch);
      setWtStatus({ kind: "ok", text: `Created worktree at ${wt.rel_path} (${wt.branch ?? wtTicket})` });
      setWtTicket("");
      setWtBranch("");
    } catch (err) {
      setWtStatus({ kind: "error", text: err instanceof Error ? err.message : "Worktree creation failed" });
    }
  };

  const addProject = () => {
    setDraft((curr) => ({
      ...curr,
      projects: [...(curr.projects ?? []), { name: "", path: "", kind: "git" }],
    }));
  };

  const updateProject = (idx: number, patch: Partial<ProjectSpec>) => {
    setDraft((curr) => ({
      ...curr,
      projects: (curr.projects ?? []).map((p, i) => (i === idx ? { ...p, ...patch } : p)),
    }));
  };

  const removeProject = (idx: number) => {
    setDraft((curr) => ({
      ...curr,
      projects: (curr.projects ?? []).filter((_, i) => i !== idx),
    }));
  };

  return (
    <section aria-label="Clients and projects" data-testid="client-screen">
      <header className="acf-header" style={{ marginBottom: "16px" }}>
        <h1 className="acf-h1">
          CLIENT <span className="acf-h1__mark">PROFILES</span>
        </h1>
        <div className="acf-toolbar">
          {clients.length > 0 ? (
            <button
              type="button"
              className={`acf-btn${isNew ? " acf-btn--active" : ""}`}
              onClick={handleNewClient}
            >
              NEW CLIENT
            </button>
          ) : null}
        </div>
      </header>

      <div className="acf-tablist" role="tablist" aria-label="Client selector" style={{ marginBottom: "16px" }}>
        {clients.map((rec) => {
          const active = rec.profile.id === selectedClientId;
          return (
            <button
              key={rec.profile.id}
              type="button"
              role="tab"
              aria-selected={active}
              className={`acf-tab${active ? " acf-tab--active" : ""}`}
              onClick={() => onSelectClientId(rec.profile.id)}
            >
              <span
                className="acf-swatch"
                style={{ backgroundColor: rec.profile.color || "#FFD600" }}
                aria-hidden="true"
              />
              <span>{rec.profile.name}</span>
              <span className={`acf-status-badge ${rec.broken ? "acf-status-badge--error" : "acf-status-badge--running"}`}>
                {rec.broken ? "BROKEN" : "READY"}
              </span>
            </button>
          );
        })}
      </div>

      {selectedRecord?.broken ? (
        <div className="acf-banner acf-banner--error" role="alert" style={{ marginBottom: "16px" }}>
          <span>BROKEN PROFILE: {selectedRecord.broken_reason ?? "Unknown error"}</span>
        </div>
      ) : null}

      {feedback ? (
        <div
          className={`acf-banner ${feedback.kind === "error" ? "acf-banner--error" : "acf-banner--ok"}`}
          role={feedback.kind === "error" ? "alert" : "status"}
          style={{ marginBottom: "16px" }}
        >
          <span>{feedback.text}</span>
          {startedLoginSessionId ? (
            <button
              type="button"
              className="acf-btn acf-btn--primary"
              onClick={() => onJumpSession(startedLoginSessionId)}
            >
              OPEN LOGIN SESSION
            </button>
          ) : null}
        </div>
      ) : null}

      <form ref={formRef} className="acf-card" onSubmit={(e) => void handleSave(e)} style={{ marginBottom: "16px" }}>
        <div className="acf-card__header">
          <h2 className="acf-h2">
            {isNew
              ? clients.length === 0
                ? "Create Your First Client Profile"
                : "Create Client Profile"
              : `Edit ${draft.name || draft.id}`}
          </h2>
          <div className="acf-toolbar">
            {!isNew && onStartSession && !selectedRecord?.broken ? (
              <button
                type="button"
                className="acf-btn"
                onClick={() => void onStartSession({ client_id: draft.id })}
              >
                START SESSION
              </button>
            ) : null}
            {!isNew && onDeleteClient ? (
              confirmDelete ? (
                <>
                  <button type="button" className="acf-btn acf-btn--danger" onClick={() => void handleDeleteClient()}>
                    CONFIRM DELETE
                  </button>
                  <button type="button" className="acf-btn" onClick={() => setConfirmDelete(false)}>
                    CANCEL
                  </button>
                </>
              ) : (
                <button type="button" className="acf-btn acf-btn--danger" onClick={() => setConfirmDelete(true)}>
                  DELETE CLIENT
                </button>
              )
            ) : null}
          </div>
        </div>

        {/* Minimal Configuration */}
        <div data-testid="client-minimal-config" style={{ display: "flex", flexDirection: "column", gap: "12px" }}>
          <div className="acf-card__header">
            <h3 className="acf-h2" style={{ fontSize: "13px" }}>Minimal Configuration</h3>
          </div>
          <p className="acf-section-note">
            Required settings to create a client. Everything else uses safe defaults (root folder &quot;.&quot; as the project, auto-isolated login volumes, default base image, and harness allowlist).
          </p>
          <div className="acf-form-grid">
            <div className="acf-field">
              <FieldLabel
                htmlFor="client-display-name"
                label="Display Name"
                help="Human-friendly name shown in the sidebar, session frames, and ACF screens (e.g. Acme Corp). Can be changed anytime."
              />
              <input
                ref={displayNameRef}
                id="client-display-name"
                className="acf-input"
                value={draft.name}
                onChange={(e) => {
                  const name = e.target.value;
                  setDraft((curr) => ({
                    ...curr,
                    name,
                    id: isNew && !idManuallyEdited ? slugifyClientId(name) : curr.id,
                  }));
                }}
                placeholder="Acme Corp"
                required
              />
            </div>
            <div className="acf-field">
              <FieldLabel
                htmlFor="client-id"
                label="Client ID"
                help="Immutable lowercase identifier (a-z, 0-9, hyphens) used for isolated Docker volumes and networks. Auto-filled from Display Name when creating."
              />
              <input
                id="client-id"
                className="acf-input"
                value={draft.id}
                disabled={!isNew}
                onChange={(e) => {
                  setIdManuallyEdited(true);
                  setDraft({ ...draft, id: e.target.value });
                }}
                placeholder="acme"
                required
              />
            </div>
            <div className="acf-field">
              <FieldLabel
                htmlFor="client-root-folder"
                label="Root Folder"
                help="Absolute host directory mounted at /work inside this client's containers. Click BROWSE… to pick a folder or type a path. Must not be /, your home folder, a symlink, contain .ssh, or overlap another client's root."
              />
              <div className="acf-path-picker">
                <input
                  id="client-root-folder"
                  className="acf-input"
                  value={draft.root}
                  onChange={(e) => setDraft({ ...draft, root: e.target.value })}
                  placeholder="/path/to/clients/acme"
                  required
                />
                <button
                  type="button"
                  className="acf-btn"
                  aria-label="Browse Root Folder"
                  disabled={pickingTarget !== null}
                  onClick={() => void handleBrowseFolder("root")}
                >
                  {pickingTarget === "root" ? "OPENING…" : "BROWSE…"}
                </button>
              </div>
            </div>
            <div className="acf-field">
              <FieldLabel
                htmlFor="client-default-harness"
                label="Default Harness"
                help="Default agent CLI launched for this client (Claude Code or Antigravity). On new clients, changing this also switches the default egress allowlist."
              />
              <select
                id="client-default-harness"
                className="acf-select"
                value={draft.default_harness}
                onChange={(e) => {
                  const nextHarness = e.target.value as "claude" | "agy";
                  setDraft((curr) => ({ ...curr, default_harness: nextHarness }));
                  if (isNew && !allowlistManuallyEdited) {
                    setAllowlistText(DEFAULT_ALLOWLISTS[nextHarness].join("\n"));
                  }
                }}
              >
                <option value="claude">claude (Claude Code)</option>
                <option value="agy">agy (Antigravity)</option>
              </select>
            </div>
            <div className="acf-field">
              <FieldLabel
                htmlFor="client-swatch-color"
                label="Swatch Color"
                help="Visual identification color shown on the sidebar dot, client tab, and terminal pane frames so you never mix up clients."
              />
              <div className="acf-color-picker">
                <input
                  id="client-swatch-color"
                  type="color"
                  className="acf-color-swatch-input"
                  value={normalizeHexColor(draft.color)}
                  onChange={(e) => setDraft({ ...draft, color: e.target.value.toUpperCase() })}
                />
                <input
                  type="text"
                  className="acf-input"
                  aria-label="Swatch Color hex"
                  value={draft.color ?? "#FFD600"}
                  onChange={(e) => setDraft({ ...draft, color: e.target.value })}
                  placeholder="#FFD600"
                />
              </div>
            </div>
          </div>
          <div className="acf-form-actions">
            {isNew ? (
              <p className="acf-section-note">
                Fill Display Name, Client ID, and an existing local Root Folder path, then click Create Client.
              </p>
            ) : (
              <span />
            )}
            <button type="submit" className="acf-btn acf-btn--primary" disabled={saving}>
              {saving ? (isNew ? "CREATING…" : "SAVING…") : isNew ? "CREATE CLIENT" : "SAVE PROFILE"}
            </button>
          </div>
        </div>

        {/* Advanced Configuration */}
        <div className="acf-advanced-wrap">
          <button
            type="button"
            className="acf-advanced-toggle"
            aria-expanded={showAdvanced}
            aria-controls="client-advanced-config"
            onClick={() => setShowAdvanced((v) => !v)}
          >
            <span>Advanced Configuration (repos, image, allowlist, login volumes, dependencies, limits, git policy)</span>
            <span>{showAdvanced ? "HIDE ▲" : "SHOW ▼"}</span>
          </button>

          {showAdvanced ? (
            <div id="client-advanced-config" className="acf-advanced-panel" data-testid="client-advanced-config">
              {/* Default Base Image */}
              <div className="acf-field">
                <FieldLabel
                  htmlFor="client-base-image"
                  label="Default Base Image"
                  help="Container image tag used when starting sessions without a per-repo devcontainer build (pre-filled with acf-factory-harness:local)."
                />
                <input
                  id="client-base-image"
                  className="acf-input"
                  value={draft.default_base_image ?? ""}
                  onChange={(e) => setDraft({ ...draft, default_base_image: e.target.value })}
                  placeholder={DEFAULT_BASE_IMAGE}
                />
              </div>

              {/* Repos / Projects */}
              <div className="acf-card__header">
                <h3 className="acf-h2" style={{ fontSize: "13px" }}>Repos &amp; Folders</h3>
                <div className="acf-toolbar">
                  <button
                    type="button"
                    className="acf-btn"
                    disabled={!draft.root.trim() || scanningSubfolders}
                    onClick={() => void handleScanSubfolders()}
                  >
                    {scanningSubfolders ? "SCANNING…" : "SCAN SUBFOLDERS"}
                  </button>
                  <button type="button" className="acf-btn" onClick={addProject}>
                    ADD REPO
                  </button>
                </div>
              </div>
              <p className="acf-section-note">
                Optional. Leave empty to use the Root Folder itself (&quot;.&quot;) as your project. Use SCAN SUBFOLDERS to pick existing folders with git/plain-folder auto-detection.
              </p>
              {scanError ? (
                <div className="acf-banner acf-banner--error" role="alert">
                  <span>{scanError}</span>
                </div>
              ) : null}
              {discoveredSubfolders ? (
                <div className="acf-list" data-testid="discovered-subfolders">
                  <div className="acf-row">
                    <div className="acf-row__meta">
                      <div className="acf-row__title">
                        <span className="acf-mono">.</span>
                        <span>Root folder</span>
                        <span className="acf-status-badge acf-status-badge--idle">
                          {discoveredSubfolders.root_kind.toUpperCase()}
                        </span>
                      </div>
                      <span className="acf-mono acf-muted">{discoveredSubfolders.root}</span>
                    </div>
                    <button
                      type="button"
                      className="acf-btn"
                      disabled={(draft.projects ?? []).some((p) => p.path === ".")}
                      onClick={() =>
                        addDiscoveredProject({
                          name: draft.name.trim() || "root",
                          path: ".",
                          kind: discoveredSubfolders.root_kind,
                        })
                      }
                    >
                      {(draft.projects ?? []).some((p) => p.path === ".") ? "ADDED" : "ADD"}
                    </button>
                  </div>
                  {discoveredSubfolders.subfolders.length === 0 ? (
                    <p className="acf-muted">No child folders found inside this root.</p>
                  ) : (
                    discoveredSubfolders.subfolders.map((sub) => {
                      const alreadyAdded = (draft.projects ?? []).some((p) => p.path === sub.path);
                      return (
                        <div key={sub.path} className="acf-row">
                          <div className="acf-row__meta">
                            <div className="acf-row__title">
                              <span className="acf-mono">{sub.name}</span>
                              <span className="acf-status-badge acf-status-badge--idle">
                                {sub.kind.toUpperCase()}
                              </span>
                            </div>
                            <span className="acf-mono acf-muted">relative path: {sub.path}</span>
                          </div>
                          <button
                            type="button"
                            className="acf-btn acf-btn--primary"
                            aria-label={`Add subfolder ${sub.name}`}
                            disabled={alreadyAdded}
                            onClick={() => addDiscoveredProject({ name: sub.name, path: sub.path, kind: sub.kind })}
                          >
                            {alreadyAdded ? "ADDED" : "ADD"}
                          </button>
                        </div>
                      );
                    })
                  )}
                </div>
              ) : null}
              {(draft.projects ?? []).length === 0 ? (
                <p className="acf-muted">No repos configured under this client root (root folder &quot;.&quot; is used by default).</p>
              ) : (
                <div className="acf-list">
                  {(draft.projects ?? []).map((proj, idx) => (
                    <div key={idx} className="acf-form-grid" style={{ alignItems: "end" }}>
                      <div className="acf-field">
                        <FieldLabel
                          htmlFor={`client-proj-name-${idx}`}
                          label="Repo Name"
                          help="Friendly label shown in repository dropdowns across Knowledge, Decisions, Blueprints, and Pipelines screens."
                        />
                        <input
                          id={`client-proj-name-${idx}`}
                          className="acf-input"
                          value={proj.name ?? ""}
                          onChange={(e) => updateProject(idx, { name: e.target.value })}
                          placeholder="claims-api"
                        />
                      </div>
                      <div className="acf-field">
                        <FieldLabel
                          htmlFor={`client-proj-path-${idx}`}
                          label="Relative Path"
                          help="Path inside the client's Root Folder (e.g. billing-api for /path/to/acme/billing-api, or . for the root folder itself)."
                        />
                        <input
                          id={`client-proj-path-${idx}`}
                          className="acf-input"
                          value={proj.path}
                          onChange={(e) => updateProject(idx, { path: e.target.value })}
                          placeholder="claims-api"
                        />
                      </div>
                      <div className="acf-field">
                        <FieldLabel
                          htmlFor={`client-proj-kind-${idx}`}
                          label="Kind"
                          help="Use git for Git repositories (worktrees + git broker) or plain-folder for non-git folders (private snapshots for diffs and undo)."
                        />
                        <select
                          id={`client-proj-kind-${idx}`}
                          className="acf-select"
                          value={proj.kind}
                          onChange={(e) => updateProject(idx, { kind: e.target.value as ProjectSpec["kind"] })}
                        >
                          <option value="git">git</option>
                          <option value="plain-folder">plain-folder</option>
                        </select>
                      </div>
                      <button
                        type="button"
                        className="acf-btn acf-btn--danger"
                        onClick={() => removeProject(idx)}
                      >
                        REMOVE
                      </button>
                    </div>
                  ))}
                </div>
              )}

              {/* Allowlist */}
              <div className="acf-field">
                <FieldLabel
                  htmlFor="client-allowlist"
                  label="Egress Allowlist (host:port per line)"
                  help="Outbound host:port endpoints this client's sessions may reach through the egress proxy. Cannot be empty. GitHub hosts stay forbidden here (remote git/gh use the git broker)."
                />
                <textarea
                  id="client-allowlist"
                  className="acf-textarea"
                  value={allowlistText}
                  onChange={(e) => {
                    setAllowlistManuallyEdited(true);
                    setAllowlistText(e.target.value);
                  }}
                />
              </div>

              {/* Login volumes */}
              <div className="acf-card__header">
                <h3 className="acf-h2" style={{ fontSize: "13px" }}>Login Volumes</h3>
              </div>
              <p className="acf-section-note">
                Optional. Leave blank to auto-create isolated Docker volumes (login-&lt;id&gt;-claude / login-&lt;id&gt;-agy). Only set a name if you intentionally want two clients to share one login.
              </p>
              <div className="acf-form-grid">
                <div className="acf-field">
                  <FieldLabel
                    htmlFor="client-login-claude"
                    label="Claude Login Volume"
                    help="Docker volume storing Claude Code auth state (CLAUDE_CONFIG_DIR). Leave blank for automatic per-client isolation."
                  />
                  <input
                    id="client-login-claude"
                    className="acf-input"
                    value={draft.login_volumes?.claude ?? ""}
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        login_volumes: { ...(draft.login_volumes ?? {}), claude: e.target.value },
                      })
                    }
                    placeholder="acf-login-claude-acme"
                  />
                </div>
                <div className="acf-field">
                  <FieldLabel
                    htmlFor="client-login-agy"
                    label="Antigravity Login Volume"
                    help="Docker volume storing Antigravity CLI auth state (~/.gemini). Leave blank for automatic per-client isolation."
                  />
                  <input
                    id="client-login-agy"
                    className="acf-input"
                    value={draft.login_volumes?.agy ?? ""}
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        login_volumes: { ...(draft.login_volumes ?? {}), agy: e.target.value },
                      })
                    }
                    placeholder="acf-login-agy-acme"
                  />
                </div>
              </div>

              {/* Dependencies */}
              <div className="acf-card__header">
                <h3 className="acf-h2" style={{ fontSize: "13px" }}>Dependencies</h3>
                <button type="button" className="acf-btn" onClick={addService}>
                  ADD SERVICE
                </button>
              </div>
              <div className="acf-form-grid">
                <div className="acf-field">
                  <FieldLabel
                    htmlFor="client-host-ports"
                    label="Host Ports (comma-separated)"
                    help="Localhost ports on your host machine (1-65535) that sessions may reach through the egress forwarder (e.g. 5432, 6379)."
                  />
                  <input
                    id="client-host-ports"
                    className="acf-input"
                    value={hostPortsText}
                    onChange={(e) => setHostPortsText(e.target.value)}
                    placeholder="5432, 6379"
                  />
                </div>
                <div className="acf-field">
                  <FieldLabel
                    htmlFor="client-external-tcp"
                    label="External TCP (host:port per line)"
                    help="External non-HTTP TCP dependencies (e.g. db.example.com:5432) allowed through the client's egress proxy."
                  />
                  <textarea
                    id="client-external-tcp"
                    className="acf-textarea"
                    value={externalTCPText}
                    onChange={(e) => setExternalTCPText(e.target.value)}
                    placeholder="db.example.com:5432"
                  />
                </div>
              </div>
              {(draft.dependencies?.services ?? []).length > 0 ? (
                <div className="acf-list">
                  {(draft.dependencies?.services ?? []).map((svc, idx) => (
                    <div key={idx} className="acf-form-grid" style={{ alignItems: "end" }}>
                      <div className="acf-field">
                        <FieldLabel
                          htmlFor={`client-svc-name-${idx}`}
                          label="Service Name"
                          help="Hostname used inside the session private network to connect to this service container (e.g. postgres)."
                        />
                        <input
                          id={`client-svc-name-${idx}`}
                          className="acf-input"
                          value={svc.name}
                          onChange={(e) => updateService(idx, { name: e.target.value })}
                          placeholder="postgres"
                        />
                      </div>
                      <div className="acf-field">
                        <FieldLabel
                          htmlFor={`client-svc-image-${idx}`}
                          label="Image"
                          help="Container image for this per-session service (e.g. postgres:16-alpine or mysql:8)."
                        />
                        <input
                          id={`client-svc-image-${idx}`}
                          className="acf-input"
                          value={svc.image}
                          onChange={(e) => updateService(idx, { image: e.target.value })}
                          placeholder="postgres:16-alpine"
                        />
                      </div>
                      <div className="acf-field">
                        <FieldLabel
                          htmlFor={`client-svc-mem-${idx}`}
                          label="Memory (MB)"
                          help="Memory cap in MB for this service container (defaults to 512 MB)."
                        />
                        <input
                          id={`client-svc-mem-${idx}`}
                          type="number"
                          className="acf-input"
                          value={svc.memory_mb ?? 512}
                          onChange={(e) => updateService(idx, { memory_mb: Number(e.target.value) })}
                        />
                      </div>
                      <div className="acf-checkbox-wrap">
                        <label className="acf-checkbox-row" htmlFor={`client-svc-persist-${idx}`}>
                          <input
                            id={`client-svc-persist-${idx}`}
                            type="checkbox"
                            checked={Boolean(svc.persist_data)}
                            onChange={(e) => updateService(idx, { persist_data: e.target.checked })}
                          />
                          <span>Persist data</span>
                        </label>
                        <HelpTooltip
                          label="Persist data"
                          text="Keep this service's data in a per-client Docker volume across sessions instead of wiping it when a session stops."
                        />
                      </div>
                      <button
                        type="button"
                        className="acf-btn acf-btn--danger"
                        onClick={() => removeService(idx)}
                      >
                        REMOVE
                      </button>
                    </div>
                  ))}
                </div>
              ) : null}

              {/* Limits */}
              <div className="acf-card__header">
                <h3 className="acf-h2" style={{ fontSize: "13px" }}>Resource Limits</h3>
              </div>
              <div className="acf-form-grid">
                <div className="acf-field">
                  <FieldLabel
                    htmlFor="client-limit-memory"
                    label="Memory (MB)"
                    help="Maximum RAM in MB for each session container (default 2048 MB). Checked against engine free memory before start."
                  />
                  <input
                    id="client-limit-memory"
                    type="number"
                    className="acf-input"
                    value={draft.limits.memory_mb}
                    onChange={(e) =>
                      setDraft({ ...draft, limits: { ...draft.limits, memory_mb: Number(e.target.value) } })
                    }
                  />
                </div>
                <div className="acf-field">
                  <FieldLabel
                    htmlFor="client-limit-svc-memory"
                    label="Service Memory (MB)"
                    help="Default RAM limit in MB for per-session service containers and compose services (default 512 MB)."
                  />
                  <input
                    id="client-limit-svc-memory"
                    type="number"
                    className="acf-input"
                    value={draft.limits.service_memory_mb}
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        limits: { ...draft.limits, service_memory_mb: Number(e.target.value) },
                      })
                    }
                  />
                </div>
                <div className="acf-field">
                  <FieldLabel
                    htmlFor="client-limit-cpus"
                    label="CPUs"
                    help="Maximum CPU cores each session container may use (supports fractions like 0.5 or 2)."
                  />
                  <input
                    id="client-limit-cpus"
                    type="number"
                    step="0.5"
                    className="acf-input"
                    value={draft.limits.cpus}
                    onChange={(e) =>
                      setDraft({ ...draft, limits: { ...draft.limits, cpus: Number(e.target.value) } })
                    }
                  />
                </div>
                <div className="acf-field">
                  <FieldLabel
                    htmlFor="client-limit-pids"
                    label="PIDs"
                    help="Maximum number of processes/threads allowed inside each session container to prevent fork bombs (default 512)."
                  />
                  <input
                    id="client-limit-pids"
                    type="number"
                    className="acf-input"
                    value={draft.limits.pids}
                    onChange={(e) =>
                      setDraft({ ...draft, limits: { ...draft.limits, pids: Number(e.target.value) } })
                    }
                  />
                </div>
              </div>

              {/* Git policy */}
              <div className="acf-card__header">
                <h3 className="acf-h2" style={{ fontSize: "13px" }}>Git Policy</h3>
              </div>
              <div className="acf-form-grid">
                <div className="acf-field">
                  <FieldLabel
                    htmlFor="client-git-ssh-alias"
                    label="SSH Host Alias"
                    help="Optional ~/.ssh/config Host alias used on the host by the git broker to isolate this client's SSH identity (e.g. github-acme)."
                  />
                  <input
                    id="client-git-ssh-alias"
                    className="acf-input"
                    value={draft.git_policy.ssh_host_alias ?? ""}
                    onChange={(e) =>
                      setDraft({
                        ...draft,
                        git_policy: { ...draft.git_policy, ssh_host_alias: e.target.value },
                      })
                    }
                    placeholder="github-acme"
                  />
                </div>
                <div className="acf-field">
                  <FieldLabel
                    htmlFor="client-git-gh-dir"
                    label="GH Config Dir"
                    help="Optional host directory passed as GH_CONFIG_DIR when the git broker executes allowlisted gh commands for this client."
                  />
                  <div className="acf-path-picker">
                    <input
                      id="client-git-gh-dir"
                      className="acf-input"
                      value={draft.git_policy.gh_config_dir ?? ""}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          git_policy: { ...draft.git_policy, gh_config_dir: e.target.value },
                        })
                      }
                    />
                    <button
                      type="button"
                      className="acf-btn"
                      aria-label="Browse GH Config Dir"
                      disabled={pickingTarget !== null}
                      onClick={() => void handleBrowseFolder("gh-config")}
                    >
                      {pickingTarget === "gh-config" ? "OPENING…" : "BROWSE…"}
                    </button>
                  </div>
                </div>
                <div className="acf-checkbox-wrap">
                  <label className="acf-checkbox-row" htmlFor="client-git-auto-push">
                    <input
                      id="client-git-auto-push"
                      type="checkbox"
                      checked={draft.git_policy.auto_approve_ticket_push}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          git_policy: { ...draft.git_policy, auto_approve_ticket_push: e.target.checked },
                        })
                      }
                    />
                    <span>Auto-approve ticket push</span>
                  </label>
                  <HelpTooltip
                    label="Auto-approve ticket push"
                    text="Allow fast-forward pushes to ticket branches without pausing in the approval queue. Protected branches, PRs, and comments still require approval."
                  />
                </div>
                <div className="acf-checkbox-wrap">
                  <label className="acf-checkbox-row" htmlFor="client-git-blind-review">
                    <input
                      id="client-git-blind-review"
                      type="checkbox"
                      checked={draft.git_policy.require_blind_review !== false}
                      onChange={(e) =>
                        setDraft({
                          ...draft,
                          git_policy: { ...draft.git_policy, require_blind_review: e.target.checked },
                        })
                      }
                    />
                    <span>Require blind review</span>
                  </label>
                  <HelpTooltip
                    label="Require blind review"
                    text="Require an APPROVE verdict from a fresh blind-review session before the git broker allows pushing. Local pipeline checks always stay required."
                  />
                </div>
              </div>
            </div>
          ) : null}
        </div>
      </form>

      {!isNew ? (
        <div className="acf-grid">
          {/* Harness login trigger */}
          <article className="acf-card" aria-label="Harness login">
            <div className="acf-card__header">
              <h2 className="acf-h2">Harness Login</h2>
            </div>
            <div className="acf-form-grid">
              <div className="acf-field">
                <FieldLabel
                  htmlFor="client-login-harness"
                  label="Harness"
                  help="Choose which CLI (Claude Code or Antigravity) to authenticate inside this client's isolated login volume."
                />
                <select
                  id="client-login-harness"
                  className="acf-select"
                  value={loginHarness}
                  onChange={(e) => setLoginHarness(e.target.value as "claude" | "agy")}
                >
                  <option value="claude">Claude Code</option>
                  <option value="agy">Antigravity</option>
                </select>
              </div>
              <div className="acf-field" style={{ justifyContent: "flex-end" }}>
                <button type="button" className="acf-btn acf-btn--primary" onClick={() => void handleLogin(false)}>
                  TRIGGER HARNESS LOGIN
                </button>
              </div>
            </div>
            {sharedWarning ? (
              <div className="acf-banner acf-banner--warn" role="alert">
                <span>
                  SHARED VOLUME WARNING: &quot;{sharedWarning.login_volume}&quot; is shared with{" "}
                  {sharedWarning.other_client_ids.join(", ")}.
                </span>
                <button
                  type="button"
                  className="acf-btn acf-btn--primary"
                  onClick={() => void handleLogin(true)}
                >
                  CONFIRM SHARED LOGIN
                </button>
              </div>
            ) : null}
          </article>

          {/* Add ticket worktree */}
          <form className="acf-card" aria-label="Add ticket worktree" onSubmit={(e) => void handleCreateWorktree(e)}>
            <div className="acf-card__header">
              <h2 className="acf-h2">Add Ticket Worktree</h2>
            </div>
            <div className="acf-form-grid">
              <div className="acf-field">
                <FieldLabel
                  htmlFor="client-wt-repo"
                  label="Repo Path"
                  help="Relative path to the Git repo inside this client's Root Folder (e.g. claims-api, or . if the root folder itself is the repo)."
                />
                <input
                  id="client-wt-repo"
                  className="acf-input"
                  list="client-git-repos"
                  value={wtRepo}
                  onChange={(e) => setWtRepo(e.target.value)}
                  placeholder="claims-api"
                  required
                />
                <datalist id="client-git-repos">
                  {(draft.projects ?? [])
                    .filter((p) => p.kind === "git")
                    .map((p) => (
                      <option key={p.path} value={p.path} />
                    ))}
                </datalist>
              </div>
              <div className="acf-field">
                <FieldLabel
                  htmlFor="client-wt-ticket"
                  label="Ticket ID"
                  help="Ticket identifier used for the worktree directory name (e.g. T-18)."
                />
                <input
                  id="client-wt-ticket"
                  className="acf-input"
                  value={wtTicket}
                  onChange={(e) => setWtTicket(e.target.value)}
                  placeholder="T-18"
                  required
                />
              </div>
              <div className="acf-field">
                <FieldLabel
                  htmlFor="client-wt-branch"
                  label="Branch Name"
                  help="Git branch created or checked out for this ticket worktree (e.g. feat/t-18)."
                />
                <input
                  id="client-wt-branch"
                  className="acf-input"
                  value={wtBranch}
                  onChange={(e) => setWtBranch(e.target.value)}
                  placeholder="feat/t-18"
                  required
                />
              </div>
            </div>
            <div>
              <button type="submit" className="acf-btn acf-btn--primary">
                ADD WORKTREE
              </button>
            </div>
            {wtStatus ? (
              <div
                className={`acf-banner ${wtStatus.kind === "error" ? "acf-banner--error" : "acf-banner--ok"}`}
                role={wtStatus.kind === "error" ? "alert" : "status"}
              >
                <span>{wtStatus.text}</span>
              </div>
            ) : null}
          </form>

          {/* Secrets (names only; values stored in OS keychain) */}
          <article className="acf-card" aria-label="Client secrets">
            <div className="acf-card__header">
              <h2 className="acf-h2">Secrets (OS Keychain)</h2>
            </div>
            {secretNames.length === 0 ? (
              <p className="acf-muted">No secret references configured.</p>
            ) : (
              <div className="acf-list">
                {secretNames.map((name) => (
                  <div key={name} className="acf-row">
                    <span className="acf-mono">{name}</span>
                    <button
                      type="button"
                      className="acf-btn acf-btn--danger"
                      aria-label={`Delete secret ${name}`}
                      onClick={() => void handleDeleteSecret(name)}
                    >
                      DELETE
                    </button>
                  </div>
                ))}
              </div>
            )}
            <form className="acf-form-grid" onSubmit={(e) => void handleAddSecret(e)}>
              <div className="acf-field">
                <FieldLabel
                  htmlFor="client-secret-name"
                  label="Secret Name"
                  help="Environment variable name injected at session start (e.g. API_TOKEN). Only the name is saved in the profile."
                />
                <input
                  id="client-secret-name"
                  className="acf-input"
                  value={newSecretName}
                  onChange={(e) => setNewSecretName(e.target.value)}
                  placeholder="API_TOKEN"
                  required
                />
              </div>
              <div className="acf-field">
                <FieldLabel
                  htmlFor="client-secret-value"
                  label="Secret Value"
                  help="Secret value stored securely in your OS keychain/secret service. Never written to profile JSON, images, or audit logs."
                />
                <input
                  id="client-secret-value"
                  type="password"
                  className="acf-input"
                  value={newSecretValue}
                  onChange={(e) => setNewSecretValue(e.target.value)}
                  autoComplete="new-password"
                  required
                />
              </div>
              <div className="acf-field" style={{ justifyContent: "flex-end" }}>
                <button type="submit" className="acf-btn acf-btn--primary">
                  SAVE SECRET
                </button>
              </div>
            </form>
            {secretStatus ? (
              <div
                className={`acf-banner ${secretStatus.kind === "error" ? "acf-banner--error" : "acf-banner--ok"}`}
                role={secretStatus.kind === "error" ? "alert" : "status"}
              >
                <span>{secretStatus.text}</span>
              </div>
            ) : null}
          </article>
        </div>
      ) : null}
    </section>
  );
}
