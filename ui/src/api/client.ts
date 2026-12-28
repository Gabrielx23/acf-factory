import type { EngineStatus, SessionInfo, SessionStatus } from "../sessions/types";

export interface ProjectSpec {
  name?: string;
  path: string;
  kind: "git" | "plain-folder";
}

export interface ResourceLimits {
  memory_mb: number;
  service_memory_mb: number;
  cpus: number;
  pids: number;
}

export interface ServiceSpec {
  name: string;
  image: string;
  persist_data?: boolean;
  memory_mb?: number;
}

export interface DependenciesSpec {
  host_ports?: number[];
  external_tcp?: string[];
  services?: ServiceSpec[];
}

export interface GitPolicy {
  ssh_host_alias?: string;
  gh_config_dir?: string;
  auto_approve_ticket_push: boolean;
  require_blind_review: boolean | null;
}

export interface ClientProfile {
  id: string;
  name: string;
  color?: string;
  root: string;
  projects?: ProjectSpec[];
  default_harness: "claude" | "agy";
  default_base_image?: string;
  login_volumes: Record<string, string>;
  limits: ResourceLimits;
  allowlist: string[];
  dependencies?: DependenciesSpec;
  secret_names?: string[];
  git_policy: GitPolicy;
}

export interface ClientRecord {
  profile: ClientProfile;
  broken: boolean;
  broken_reason?: string;
}

export interface PendingGitWrite {
  id: string;
  session_id: string;
  client_id: string;
  tool: string;
  args: string[];
  command: string;
  target_branch: string;
  files: number;
  insertions: number;
  deletions: number;
  created_at: string;
}

export interface BlockedHostEvent {
  timestamp: string;
  client_id: string;
  target: string;
  reason: string;
}

export interface EngineCaps {
  memory_mb: number;
  service_memory_mb: number;
  cpus: number;
  pids: number;
  max_concurrent_sessions: number;
}

export interface EngineDetails {
  status: EngineStatus;
  kind?: string;
  version?: string;
  os?: string;
  arch?: string;
  socketPath?: string;
  totalMemoryBytes?: number;
  defaults: EngineCaps;
}

export interface AuditEvent {
  id: number;
  ts: string;
  kind: string;
  client_id?: string;
  session_id?: string;
  actor?: string;
  summary: string;
  details?: Record<string, unknown>;
}

export interface SharedAccountWarning {
  client_id: string;
  other_client_ids: string[];
  harness: string;
  login_volume: string;
}

export interface WorktreeInfo {
  path: string;
  rel_path: string;
  branch?: string;
  ticket_id?: string;
}

export interface StartSessionInput {
  client_id: string;
  harness?: "claude" | "agy";
  ticket_id?: string;
  ticket_branch?: string;
  work_dir?: string;
  image?: string;
  read_only?: boolean;
  start_compose?: boolean;
}

export const DEFAULT_ENGINE_CAPS: EngineCaps = {
  memory_mb: 2048,
  service_memory_mb: 512,
  cpus: 2,
  pids: 512,
  max_concurrent_sessions: 8,
};

export function formatEngineKind(kind?: string): string {
  switch (kind) {
    case "docker-desktop":
      return "Docker Desktop";
    case "docker-engine":
      return "Docker Engine";
    case "podman":
      return "Podman";
    default:
      return kind ? kind : "Container engine";
  }
}

export function formatMemoryBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) {
    return "Unknown";
  }
  const gib = bytes / (1024 * 1024 * 1024);
  if (gib >= 1) {
    return `${gib.toFixed(1)} GB`;
  }
  return `${Math.round(bytes / (1024 * 1024))} MB`;
}

function mapSessionState(raw: unknown): SessionStatus {
  switch (raw) {
    case "running":
    case "needs_input":
    case "idle":
    case "stopped":
    case "lost":
    case "error":
      return raw;
    default:
      return "idle";
  }
}

export function mapSessionRecord(raw: Record<string, unknown>): SessionInfo {
  const clientId = String(raw.client_id ?? raw.clientId ?? "unknown");
  const workDir = String(raw.host_work_dir ?? raw.repoName ?? "");
  const repoLeaf = workDir.split("/").filter(Boolean).pop() ?? clientId;
  return {
    id: String(raw.id ?? ""),
    clientId,
    clientName: String(raw.client_name ?? raw.clientName ?? clientId),
    clientColor: String(raw.client_color ?? raw.clientColor ?? "#FFD600"),
    harness: String(raw.harness ?? "claude"),
    ticket: String(raw.ticket_id ?? raw.ticket ?? "session"),
    repoName: String(raw.repoName ?? repoLeaf),
    status: mapSessionState(raw.status ?? raw.state),
    networkLabel: raw.network_name ? `net ${String(raw.network_name)}` : undefined,
  };
}

async function readErrorMessage(res: Response, fallback: string): Promise<string> {
  const body = await res.json().catch(() => null);
  if (body && typeof body.error === "string" && body.error.trim()) {
    return body.error;
  }
  return fallback;
}

export async function fetchEngineDetails(): Promise<EngineDetails> {
  const res = await fetch("/api/engine", { credentials: "same-origin" });
  const body = await res.json().catch(() => ({}));
  const defaults: EngineCaps = body?.defaults ?? DEFAULT_ENGINE_CAPS;
  if (res.ok && body.status === "available") {
    const kind = body.engine?.kind as string | undefined;
    const version = body.engine?.version as string | undefined;
    return {
      status: {
        status: "available",
        engineName: formatEngineKind(kind),
        version,
        detail: version ? `v${version}` : undefined,
      },
      kind,
      version,
      os: body.engine?.os,
      arch: body.engine?.arch,
      socketPath: body.engine?.socket_path,
      totalMemoryBytes: body.engine?.total_memory_bytes,
      defaults,
    };
  }
  return {
    status: {
      status: body.status === "refused" ? "refused" : "unavailable",
      detail: body.error ?? "Unavailable",
    },
    defaults,
  };
}

export async function fetchClients(): Promise<ClientRecord[]> {
  const res = await fetch("/api/clients", { credentials: "same-origin" });
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "Failed to load clients"));
  }
  const body = await res.json();
  return Array.isArray(body?.clients) ? body.clients : [];
}

export interface SubfolderEntry {
  name: string;
  path: string;
  kind: "git" | "plain-folder";
}

export interface SubfoldersResponse {
  root: string;
  root_kind: "git" | "plain-folder";
  subfolders: SubfolderEntry[];
}

export async function pickHostFolder(
  purpose: "root" | "gh-config" = "root",
): Promise<{ path?: string; cancelled?: boolean }> {
  const res = await fetch("/api/fs/pick-folder", {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ purpose }),
  });
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "Failed to open folder picker"));
  }
  return res.json();
}

export async function listRootSubfolders(root: string): Promise<SubfoldersResponse> {
  const res = await fetch("/api/fs/subfolders", {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root }),
  });
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "Failed to scan subfolders"));
  }
  return res.json();
}

export async function saveClientProfile(
  profile: ClientProfile,
  isNew: boolean,
): Promise<ClientProfile> {
  const url = isNew ? "/api/clients" : `/api/clients/${encodeURIComponent(profile.id)}`;
  const res = await fetch(url, {
    method: isNew ? "POST" : "PUT",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(profile),
  });
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "Failed to save client profile"));
  }
  const body = await res.json();
  return body.client;
}

export async function deleteClient(clientId: string): Promise<void> {
  const res = await fetch(`/api/clients/${encodeURIComponent(clientId)}`, {
    method: "DELETE",
    credentials: "same-origin",
  });
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "Failed to delete client profile"));
  }
}

export async function fetchClientSecrets(clientId: string): Promise<string[]> {
  const res = await fetch(`/api/clients/${encodeURIComponent(clientId)}/secrets`, {
    credentials: "same-origin",
  });
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "Failed to load secret names"));
  }
  const body = await res.json();
  return Array.isArray(body?.names) ? body.names : [];
}

export async function setClientSecret(clientId: string, name: string, value: string): Promise<void> {
  const res = await fetch(`/api/clients/${encodeURIComponent(clientId)}/secrets`, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ name, value }),
  });
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "Failed to save secret"));
  }
}

export async function deleteClientSecret(clientId: string, name: string): Promise<void> {
  const res = await fetch(
    `/api/clients/${encodeURIComponent(clientId)}/secrets/${encodeURIComponent(name)}`,
    { method: "DELETE", credentials: "same-origin" },
  );
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "Failed to delete secret"));
  }
}

export async function triggerClientLogin(
  clientId: string,
  harness: "claude" | "agy",
  confirmShared: boolean,
): Promise<{ session?: SessionInfo; sharedWarning?: SharedAccountWarning }> {
  const res = await fetch(`/api/clients/${encodeURIComponent(clientId)}/login`, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ harness, confirm_shared: confirmShared }),
  });
  const body = await res.json().catch(() => ({}));
  if (res.status === 409 && body?.shared_warning) {
    return { sharedWarning: body.shared_warning };
  }
  if (!res.ok) {
    throw new Error(body?.error ?? "Failed to start login session");
  }
  return {
    session: body?.session ? mapSessionRecord(body.session) : undefined,
    sharedWarning: body?.shared_warning,
  };
}

export async function createTicketWorktree(
  clientId: string,
  repoPath: string,
  ticketId: string,
  branch: string,
): Promise<WorktreeInfo> {
  const res = await fetch(`/api/clients/${encodeURIComponent(clientId)}/worktrees`, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ repo_path: repoPath, ticket_id: ticketId, branch }),
  });
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "Failed to create worktree"));
  }
  const body = await res.json();
  return body.worktree;
}

export async function fetchSessions(): Promise<SessionInfo[]> {
  const res = await fetch("/api/sessions", { credentials: "same-origin" });
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "Failed to load sessions"));
  }
  const body = await res.json();
  if (!Array.isArray(body?.sessions)) {
    return [];
  }
  return body.sessions.map((s: Record<string, unknown>) => mapSessionRecord(s));
}

export async function startSession(input: StartSessionInput): Promise<SessionInfo> {
  const res = await fetch("/api/sessions", {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "Failed to start session"));
  }
  const body = await res.json();
  return mapSessionRecord(body.session);
}

export async function stopSession(sessionId: string): Promise<void> {
  const res = await fetch(`/api/sessions/${encodeURIComponent(sessionId)}/stop`, {
    method: "POST",
    credentials: "same-origin",
  });
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "Failed to stop session"));
  }
}

export async function restartSession(sessionId: string): Promise<SessionInfo> {
  const res = await fetch(`/api/sessions/${encodeURIComponent(sessionId)}/restart`, {
    method: "POST",
    credentials: "same-origin",
  });
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "Failed to restart session"));
  }
  const body = await res.json();
  return mapSessionRecord(body.session);
}

export async function fetchPendingWrites(): Promise<PendingGitWrite[]> {
  const res = await fetch("/api/broker/pending", { credentials: "same-origin" });
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "Failed to load pending git writes"));
  }
  const body = await res.json();
  return Array.isArray(body?.requests) ? body.requests : [];
}

export async function decidePendingWrite(id: string, decision: "approve" | "deny"): Promise<void> {
  const res = await fetch(`/api/broker/pending/${encodeURIComponent(id)}/${decision}`, {
    method: "POST",
    credentials: "same-origin",
  });
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, `Failed to ${decision} git write`));
  }
}

export async function fetchBlockedHosts(): Promise<BlockedHostEvent[]> {
  const res = await fetch("/api/egress/blocked", { credentials: "same-origin" });
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "Failed to load blocked hosts"));
  }
  const body = await res.json();
  return Array.isArray(body?.events) ? body.events : [];
}

export async function fetchAuditEvents(filter: {
  clientId?: string;
  kind?: string;
  limit?: number;
}): Promise<AuditEvent[]> {
  const params = new URLSearchParams();
  if (filter.clientId?.trim()) {
    params.set("client_id", filter.clientId.trim());
  }
  if (filter.kind?.trim()) {
    params.set("kind", filter.kind.trim());
  }
  if (filter.limit && filter.limit > 0) {
    params.set("limit", String(filter.limit));
  }
  const qs = params.toString();
  const res = await fetch(`/api/audit${qs ? `?${qs}` : ""}`, { credentials: "same-origin" });
  if (!res.ok) {
    throw new Error(await readErrorMessage(res, "Failed to load audit log"));
  }
  const body = await res.json();
  return Array.isArray(body?.events) ? body.events : [];
}
