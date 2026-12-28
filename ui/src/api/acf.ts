export interface TermEntry {
  name: string;
  status: string;
}

export interface KBNote {
  path: string;
  name: string;
  kind: string;
  id?: string;
  title: string;
  context?: string;
  level?: string;
  status: string;
  approver?: string;
  updated?: string;
  sha256: string;
  content: string;
  frontmatter?: Record<string, string>;
  links?: string[];
  terms?: TermEntry[];
}

export interface RawFile {
  name: string;
  path: string;
  size: number;
}

export interface UnreadableFile {
  path: string;
  reason: string;
}

export interface BrokenLink {
  source: string;
  target: string;
}

export interface MetricRow {
  week: string;
  job_type: string;
  prs_merged: string;
  first_pass_rate: string;
  avg_rework_cycles: string;
  avg_tokens: string;
  avg_cost_usd: string;
  budget_breaches: string;
  autonomy_level: string;
}

export interface TicketSummary {
  path: string;
  id: string;
  title: string;
  state: string;
  context?: string;
  repo?: string;
  model?: string;
  budget?: string;
}

export interface RepoView {
  repo_path: string;
  acf_installed: boolean;
  acf_version?: string;
  pinned_version: string;
  read_only: boolean;
  warning?: string;
  kb_layout: string;
  local_checks_found: boolean;
  fingerprint: string;
  index?: KBNote;
  language: KBNote[];
  decisions: KBNote[];
  architecture: KBNote[];
  raw_inbox: RawFile[];
  session_sync_drafts: KBNote[];
  blueprints: KBNote[];
  tickets: TicketSummary[];
  retrospectives: KBNote[];
  metrics: MetricRow[];
  broken_links: BrokenLink[];
  unreadable_files: UnreadableFile[];
}

export interface SkillRun {
  id: string;
  client_id: string;
  repo_path: string;
  skill: string;
  target_path?: string;
  screen?: string;
  session_id?: string;
  harness?: string;
  status: string;
  result?: string;
  created_at: string;
  updated_at: string;
}

export interface PipelineStep {
  order: number;
  name: string;
  status: string;
  log?: string;
}

export interface PipelineRun {
  id: string;
  client_id: string;
  repo_path: string;
  ref_id: string;
  session_id?: string;
  status: string;
  local_checks_missing?: boolean;
  output: string;
  steps?: PipelineStep[];
  created_at: string;
  finished_at: string;
}

export interface BlindReview {
  id: string;
  client_id: string;
  repo_path: string;
  ref_id: string;
  ticket_id?: string;
  builder_session_id?: string;
  builder_harness?: string;
  review_session_id?: string;
  review_harness: string;
  family_mode: string;
  verdict: string;
  findings?: string;
  sent_to_builder_at?: string;
  created_at: string;
  updated_at: string;
}

export interface InboxItem {
  id: string;
  category: string;
  severity: string;
  client_id: string;
  repo_path?: string;
  summary: string;
  screen: string;
  target_id?: string;
}

export interface SnapshotInfo {
  id: string;
  client_id: string;
  project_path: string;
  session_id?: string;
  kind: string;
  fingerprint: string;
  file_count: number;
  total_bytes: number;
  skipped?: Array<{ path: string; reason: string; size?: number }>;
  created_at: string;
}

export interface SnapshotDiff {
  from_id: string;
  to_id: string;
  entries: Array<{ path: string; status: string; unified_diff?: string; outside_session?: boolean; binary_or_large?: boolean }>;
  text: string;
}

async function errMsg(res: Response, fallback: string): Promise<string> {
  const b = await res.json().catch(() => null);
  return b && typeof b.error === "string" && b.error.trim() ? b.error : fallback;
}

export async function fetchACFRepo(clientId: string, repoPath: string): Promise<RepoView> {
  const qs = new URLSearchParams({ repo_path: repoPath || "." });
  const res = await fetch(`/api/acf/clients/${encodeURIComponent(clientId)}/repo?${qs}`, { credentials: "same-origin" });
  if (!res.ok) throw new Error(await errMsg(res, "Failed to load ACF repo"));
  return res.json();
}

export async function fetchACFFingerprint(clientId: string, repoPath: string): Promise<string> {
  const qs = new URLSearchParams({ repo_path: repoPath || "." });
  const res = await fetch(`/api/acf/clients/${encodeURIComponent(clientId)}/fingerprint?${qs}`, { credentials: "same-origin" });
  if (!res.ok) return "";
  const body = await res.json().catch(() => ({}));
  return typeof body.fingerprint === "string" ? body.fingerprint : "";
}

export async function installACF(
  clientId: string,
  input: { repo_path: string; session_id: string; profile?: string; upgrade?: boolean; run_configure?: boolean },
): Promise<{ installed_version: string; output: string }> {
  const res = await fetch(`/api/acf/clients/${encodeURIComponent(clientId)}/install`, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
  if (!res.ok) throw new Error(await errMsg(res, "Failed to install ACF"));
  return res.json();
}

export interface FlipResponse {
  note?: KBNote;
  conflict?: boolean;
}

export async function flipACFStatus(
  clientId: string,
  input: { repo_path: string; note_path: string; new_status: string; term_name?: string; approver?: string; expected_hash?: string },
): Promise<FlipResponse> {
  const res = await fetch(`/api/acf/clients/${encodeURIComponent(clientId)}/flip`, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
  const body = await res.json().catch(() => ({}));
  if (res.status === 409) {
    return { conflict: true, note: body.note };
  }
  if (!res.ok) throw new Error(body?.error ?? "Status flip refused");
  return body;
}

export async function runACFSkill(
  clientId: string,
  input: { repo_path: string; skill: string; target_path?: string; screen?: string; prompt_note?: string },
): Promise<SkillRun> {
  const res = await fetch(`/api/acf/clients/${encodeURIComponent(clientId)}/skills/run`, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
  if (!res.ok) throw new Error(await errMsg(res, "Failed to launch ACF skill"));
  const body = await res.json();
  return body.run;
}

export async function fetchSkillRuns(clientId: string, screen?: string): Promise<SkillRun[]> {
  const qs = new URLSearchParams({ client_id: clientId });
  if (screen) qs.set("screen", screen);
  const res = await fetch(`/api/acf/skills?${qs}`, { credentials: "same-origin" });
  if (!res.ok) return [];
  const body = await res.json();
  return Array.isArray(body?.runs) ? body.runs : [];
}

export async function fetchPipelineRuns(clientId: string, repoPath: string): Promise<PipelineRun[]> {
  const qs = new URLSearchParams({ client_id: clientId, repo_path: repoPath || "." });
  const res = await fetch(`/api/acf/pipelines?${qs}`, { credentials: "same-origin" });
  if (!res.ok) return [];
  const body = await res.json();
  return Array.isArray(body?.runs) ? body.runs : [];
}

export async function runLocalPipeline(
  clientId: string,
  input: { repo_path: string; ref_id: string; session_id: string },
): Promise<PipelineRun> {
  const res = await fetch(`/api/acf/clients/${encodeURIComponent(clientId)}/pipelines/run`, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
  if (!res.ok) throw new Error(await errMsg(res, "Failed to run local pipeline"));
  const body = await res.json();
  return body.run;
}

export async function fetchBlindReviews(clientId: string, repoPath: string): Promise<BlindReview[]> {
  const qs = new URLSearchParams({ client_id: clientId, repo_path: repoPath || "." });
  const res = await fetch(`/api/acf/reviews?${qs}`, { credentials: "same-origin" });
  if (!res.ok) return [];
  const body = await res.json();
  return Array.isArray(body?.reviews) ? body.reviews : [];
}

export async function startBlindReview(
  clientId: string,
  input: { repo_path: string; ref_id: string; ticket_id?: string; builder_session_id?: string; builder_harness?: "claude" | "agy"; diff_summary?: string },
): Promise<BlindReview> {
  const res = await fetch(`/api/acf/clients/${encodeURIComponent(clientId)}/reviews/start`, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
  if (!res.ok) throw new Error(await errMsg(res, "Failed to start blind review"));
  const body = await res.json();
  return body.review;
}

export async function sendReviewToBuilder(reviewId: string): Promise<BlindReview> {
  const res = await fetch(`/api/acf/reviews/${encodeURIComponent(reviewId)}/send-to-builder`, {
    method: "POST",
    credentials: "same-origin",
  });
  if (!res.ok) throw new Error(await errMsg(res, "Failed to send findings to builder"));
  const body = await res.json();
  return body.review;
}

export async function recordLocalMetrics(
  clientId: string,
  input: { session_id: string; repo_path?: string; job_type?: string; tokens?: string; cost_usd?: string; budget_usd?: string; rework?: number; approved?: boolean },
): Promise<string> {
  const res = await fetch(`/api/acf/clients/${encodeURIComponent(clientId)}/metrics/record`, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
  if (!res.ok) throw new Error(await errMsg(res, "Failed to record local metrics"));
  const body = await res.json();
  return String(body.output ?? "");
}

export async function fetchInbox(): Promise<InboxItem[]> {
  const res = await fetch("/api/inbox", { credentials: "same-origin" });
  if (!res.ok) throw new Error(await errMsg(res, "Failed to load inbox"));
  const body = await res.json();
  return Array.isArray(body?.items) ? body.items : [];
}

export async function fetchSnapshots(clientId: string, projectPath: string): Promise<SnapshotInfo[]> {
  const qs = new URLSearchParams({ project_path: projectPath || "." });
  const res = await fetch(`/api/clients/${encodeURIComponent(clientId)}/snapshots?${qs}`, { credentials: "same-origin" });
  if (!res.ok) return [];
  const body = await res.json();
  return Array.isArray(body?.snapshots) ? body.snapshots : [];
}

export async function captureSnapshot(clientId: string, projectPath: string, kind: "manual" | "start" | "done" = "manual"): Promise<SnapshotInfo> {
  const res = await fetch(`/api/clients/${encodeURIComponent(clientId)}/snapshots`, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ project_path: projectPath || ".", kind }),
  });
  if (!res.ok) throw new Error(await errMsg(res, "Failed to capture snapshot"));
  const body = await res.json();
  return body.snapshot;
}

export async function fetchSnapshotDiff(clientId: string, fromId: string, toId: string): Promise<SnapshotDiff> {
  const qs = new URLSearchParams({ from: fromId, to: toId });
  const res = await fetch(`/api/clients/${encodeURIComponent(clientId)}/snapshots/diff?${qs}`, { credentials: "same-origin" });
  if (!res.ok) throw new Error(await errMsg(res, "Failed to compute snapshot diff"));
  return res.json();
}

export async function restoreSnapshot(clientId: string, snapId: string): Promise<void> {
  const res = await fetch(`/api/clients/${encodeURIComponent(clientId)}/snapshots/${encodeURIComponent(snapId)}/restore`, {
    method: "POST",
    credentials: "same-origin",
  });
  if (!res.ok) throw new Error(await errMsg(res, "Failed to restore snapshot"));
}
