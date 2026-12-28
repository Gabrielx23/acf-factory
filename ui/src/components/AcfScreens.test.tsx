import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { ClientRecord } from "../api/client";
import type { SessionInfo } from "../sessions/types";
import { BlueprintsScreen } from "./BlueprintsScreen";
import { DecisionsScreen } from "./DecisionsScreen";
import { KnowledgeScreen } from "./KnowledgeScreen";
import { OverviewScreen } from "./OverviewScreen";
import { PipelinesScreen } from "./PipelinesScreen";

const CLIENTS: ClientRecord[] = [
  {
    profile: {
      id: "acme",
      name: "Acme Corp",
      root: "/clients/acme",
      projects: [{ name: "app", path: "app", kind: "plain-folder" }],
      default_harness: "claude",
      login_volumes: { claude: "login-acme-claude" },
      limits: { memory_mb: 2048, service_memory_mb: 512, cpus: 2, pids: 512 },
      allowlist: ["api.anthropic.com:443"],
      git_policy: { auto_approve_ticket_push: false, require_blind_review: true },
    },
    broken: false,
  },
];

const SESSIONS: SessionInfo[] = [
  { id: "s1", clientId: "acme", clientName: "Acme Corp", clientColor: "#FFD600", harness: "claude", ticket: "T-28", repoName: "app", status: "running" },
];

const MOCK_REPO = {
  repo_path: ".",
  acf_installed: true,
  acf_version: "0.2.5",
  pinned_version: "0.2.5",
  read_only: false,
  kb_layout: "acf-project/kb",
  local_checks_found: false,
  fingerprint: "abc123",
  language: [{ path: "acf-project/kb/language/core.md", name: "core", kind: "language", title: "Core", status: "unconfirmed", sha256: "h1", content: "# Core\n<script>alert(1)</script>" }],
  decisions: [{ path: "acf-project/kb/decisions/ADR-001.md", name: "ADR-001", kind: "decision", id: "ADR-001", title: "ADR-001: Test", status: "Proposed", sha256: "d1", content: "# ADR-001\n\n## Decision\nUse X." }],
  architecture: [],
  raw_inbox: [{ name: "idea.md", path: "acf-project/kb/raw/idea.md", size: 12 }],
  session_sync_drafts: [],
  blueprints: [],
  tickets: [{ path: "acf-project/tickets/T-31.md", id: "T-31", title: "Blueprints UI", state: "ready", context: "ui" }],
  retrospectives: [],
  metrics: [{ week: "2026-W52", job_type: "build-from-spec", prs_merged: "1", first_pass_rate: "100%", avg_rework_cycles: "0", avg_tokens: "", avg_cost_usd: "", budget_breaches: "0", autonomy_level: "1" }],
  broken_links: [],
  unreadable_files: [{ path: "bad.md", reason: "missing frontmatter" }],
};

afterEach(() => {
  vi.restoreAllMocks();
});

describe("Slice 6 ACF screens", () => {
  it("KnowledgeScreen renders safe content, unreadable files, and raw inbox", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(JSON.stringify(MOCK_REPO), { status: 200 }));
    const { container } = render(<KnowledgeScreen clients={CLIENTS} sessions={SESSIONS} onJumpSession={vi.fn()} />);
    expect(await screen.findByTestId("unreadable-files")).toHaveTextContent("bad.md");
    expect(screen.getByText("idea.md")).toBeInTheDocument();
    expect(container.querySelector("script")).toBeNull();
  });

  it("DecisionsScreen handles conflict reload and disables flips when read_only", async () => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = String(input);
      if (url.includes("/flip")) return new Response(JSON.stringify({ conflict: true, note: MOCK_REPO.decisions[0] }), { status: 409 });
      return new Response(JSON.stringify(MOCK_REPO), { status: 200 });
    });
    render(<DecisionsScreen clients={CLIENTS} onJumpSession={vi.fn()} />);
    const acceptBtn = await screen.findByRole("button", { name: "ACCEPT" });
    fireEvent.click(acceptBtn);
    expect(await screen.findByText(/changed on disk/i)).toBeInTheDocument();
    expect(fetchMock).toHaveBeenCalledWith(expect.stringContaining("/flip"), expect.objectContaining({ method: "POST" }));
  });

  it("DecisionsScreen disables ACCEPT, REJECT, and SUPERSEDE when read_only is true", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(JSON.stringify({ ...MOCK_REPO, read_only: true, warning: "Newer ACF version" }), { status: 200 }),
    );
    render(<DecisionsScreen clients={CLIENTS} onJumpSession={vi.fn()} />);
    expect(await screen.findByRole("button", { name: "ACCEPT" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "REJECT" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "SUPERSEDE" })).toBeDisabled();
    expect(screen.getByText("Newer ACF version")).toBeInTheDocument();
  });

  it("BlueprintsScreen renders tickets grouped by state", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      if (String(input).includes("/skills")) return new Response(JSON.stringify({ runs: [] }), { status: 200 });
      return new Response(JSON.stringify(MOCK_REPO), { status: 200 });
    });
    render(<BlueprintsScreen clients={CLIENTS} onStartSession={vi.fn().mockResolvedValue({})} onJumpSession={vi.fn()} />);
    expect(await screen.findByText("Blueprints UI")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "START TICKET" })).toBeInTheDocument();
  });

  it("PipelinesScreen warns on missing local-checks.sh and renders metrics chart", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = String(input);
      if (url.includes("/pipelines")) return new Response(JSON.stringify({ runs: [] }), { status: 200 });
      if (url.includes("/reviews")) return new Response(JSON.stringify({ reviews: [{ id: "r1", client_id: "acme", repo_path: ".", ref_id: "abc", review_harness: "claude", family_mode: "same-family", verdict: "REQUEST CHANGES", findings: "Fix bug", created_at: "", updated_at: "" }] }), { status: 200 });
      if (url.includes("/snapshots")) return new Response(JSON.stringify({ snapshots: [] }), { status: 200 });
      return new Response(JSON.stringify(MOCK_REPO), { status: 200 });
    });
    render(<PipelinesScreen clients={CLIENTS} sessions={SESSIONS} onJumpSession={vi.fn()} />);
    expect(await screen.findByText(/local-checks\.sh` not found/i)).toBeInTheDocument();
    expect(screen.getByText(/same-family/)).toBeInTheDocument();
    expect(screen.getByRole("img", { name: "First-pass approval chart" })).toBeInTheDocument();
  });

  it("OverviewScreen renders Waiting on You inbox and jumps on click", async () => {
    const onJumpInbox = vi.fn();
    render(
      <OverviewScreen
        clients={CLIENTS}
        sessions={SESSIONS}
        pendingWrites={[]}
        blockedHosts={[]}
        inboxItems={[{ id: "adr:1", category: "adr", severity: "warn", client_id: "acme", summary: "Proposed ADR: X", screen: "decisions" }]}
        onJumpInboxItem={onJumpInbox}
        onJumpSession={vi.fn()}
        onStopSession={vi.fn().mockResolvedValue(undefined)}
        onDecideWrite={vi.fn().mockResolvedValue(undefined)}
        onSelectClient={vi.fn()}
        onRefresh={vi.fn()}
      />,
    );
    expect(screen.getByTestId("waiting-on-you-card")).toHaveTextContent("Proposed ADR: X");
    fireEvent.click(screen.getByRole("button", { name: "OPEN" }));
    await waitFor(() => expect(onJumpInbox).toHaveBeenCalledTimes(1));
  });

  it("Client dropdown switches clients without snapping back to initialClientId", async () => {
    const secondClient: ClientRecord = {
      profile: { ...CLIENTS[0].profile, id: "harbor", name: "Harbor Health" },
      broken: false,
    };
    const fetchMock = vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(JSON.stringify(MOCK_REPO), { status: 200 }));
    render(<KnowledgeScreen clients={[CLIENTS[0], secondClient]} sessions={SESSIONS} initialClientId="acme" onJumpSession={vi.fn()} />);
    const select = (await screen.findByLabelText("Client")) as HTMLSelectElement;
    expect(select.value).toBe("acme");
    fireEvent.change(select, { target: { value: "harbor" } });
    await waitFor(() => expect(select.value).toBe("harbor"));
    expect(fetchMock).toHaveBeenCalledWith(expect.stringContaining("/clients/harbor/repo"), expect.anything());
  });

  it("ACF screens render empty-client guidance and disable skill/repo actions without calling fetch when no clients exist", () => {
    const fetchMock = vi.spyOn(globalThis, "fetch");
    const onCreateClient = vi.fn();

    const { unmount: u1 } = render(<DecisionsScreen clients={[]} onJumpSession={vi.fn()} onCreateClient={onCreateClient} />);
    expect(screen.getByTestId("no-clients-empty")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "NEW DECISION RECORD" })).toBeDisabled();
    fireEvent.click(screen.getByRole("button", { name: "CREATE CLIENT PROFILE" }));
    expect(onCreateClient).toHaveBeenCalledTimes(1);
    u1();

    const { unmount: u2 } = render(<BlueprintsScreen clients={[]} onStartSession={vi.fn()} onJumpSession={vi.fn()} onCreateClient={onCreateClient} />);
    expect(screen.getByTestId("no-clients-empty")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "KICKOFF NEW BLUEPRINT" })).toBeDisabled();
    u2();

    const { unmount: u3 } = render(<KnowledgeScreen clients={[]} sessions={[]} onJumpSession={vi.fn()} onCreateClient={onCreateClient} />);
    expect(screen.getByTestId("no-clients-empty")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "REFRESH" })).toBeDisabled();
    u3();

    const { unmount: u4 } = render(<PipelinesScreen clients={[]} sessions={[]} onJumpSession={vi.fn()} onCreateClient={onCreateClient} />);
    expect(screen.getByTestId("no-clients-empty")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "RUN LOCAL PIPELINE" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "START BLIND REVIEW" })).toBeDisabled();
    u4();

    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("DecisionsScreen disables actions and displays broken warning banner for broken clients", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(JSON.stringify(MOCK_REPO), { status: 200 }));
    const brokenClient: ClientRecord = {
      ...CLIENTS[0],
      broken: true,
      broken_reason: "root directory missing",
    };
    render(<DecisionsScreen clients={[brokenClient]} onJumpSession={vi.fn()} />);
    expect(await screen.findByText(/BROKEN CLIENT PROFILE: root directory missing/i)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "NEW DECISION RECORD" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "ACCEPT" })).toBeDisabled();
  });
});
