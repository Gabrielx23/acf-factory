import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { App } from "../App";
import { DEFAULT_ENGINE_CAPS, type ClientRecord, type PendingGitWrite } from "../api/client";
import type { SessionInfo } from "../sessions/types";
import { ClientScreen } from "./ClientScreen";
import { OverviewScreen } from "./OverviewScreen";
import { SessionsScreen } from "./SessionsScreen";
import { SettingsScreen } from "./SettingsScreen";

const SAMPLE_CLIENTS: ClientRecord[] = [
  {
    profile: {
      id: "acme",
      name: "Acme Corp",
      color: "#FFD600",
      root: "/clients/acme",
      projects: [{ name: "api", path: "api", kind: "git" }],
      default_harness: "claude",
      login_volumes: { claude: "vol_acme_claude" },
      limits: { memory_mb: 2048, service_memory_mb: 512, cpus: 2, pids: 512 },
      allowlist: ["api.anthropic.com:443"],
      git_policy: {
        ssh_host_alias: "github-acme",
        auto_approve_ticket_push: false,
        require_blind_review: true,
      },
    },
    broken: false,
  },
  {
    profile: {
      id: "harbor",
      name: "Harbor Health",
      color: "#FF7A1A",
      root: "/clients/harbor",
      projects: [],
      default_harness: "agy",
      login_volumes: { agy: "vol_harbor_agy" },
      limits: { memory_mb: 2048, service_memory_mb: 512, cpus: 2, pids: 512 },
      allowlist: ["accounts.google.com:443"],
      git_policy: {
        auto_approve_ticket_push: false,
        require_blind_review: true,
      },
    },
    broken: true,
    broken_reason: "root directory missing",
  },
];

const SAMPLE_SESSIONS: SessionInfo[] = [
  {
    id: "sess-1",
    clientId: "acme",
    clientName: "Acme Corp",
    clientColor: "#FFD600",
    harness: "claude",
    ticket: "T-18",
    repoName: "api",
    status: "running",
  },
];

const SAMPLE_WRITES: PendingGitWrite[] = [
  {
    id: "wr-1",
    session_id: "sess-1",
    client_id: "acme",
    tool: "git",
    args: ["push", "origin", "feat/t-18"],
    command: "git push origin feat/t-18",
    target_branch: "feat/t-18",
    files: 3,
    insertions: 42,
    deletions: 7,
    created_at: "2026-12-25T10:00:00Z",
  },
];

afterEach(() => {
  vi.restoreAllMocks();
});

describe("OverviewScreen", () => {
  it("renders clients, running sessions, pending writes, broken profiles, and blocked hosts with text badges", async () => {
    const onJump = vi.fn();
    const onStop = vi.fn().mockResolvedValue(undefined);
    const onDecide = vi.fn().mockResolvedValue(undefined);
    const onSelectClient = vi.fn();

    render(
      <OverviewScreen
        clients={SAMPLE_CLIENTS}
        sessions={SAMPLE_SESSIONS}
        pendingWrites={SAMPLE_WRITES}
        blockedHosts={[
          {
            timestamp: "2026-12-25T10:01:00Z",
            client_id: "acme",
            target: "evil.example:443",
            reason: "not_in_allowlist",
          },
        ]}
        onJumpSession={onJump}
        onStopSession={onStop}
        onDecideWrite={onDecide}
        onSelectClient={onSelectClient}
        onRefresh={vi.fn()}
      />,
    );

    expect(screen.getByTestId("overview-screen")).toBeInTheDocument();
    expect(screen.getByText("READY")).toBeInTheDocument();
    expect(screen.getAllByText("BROKEN").length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText("RUNNING")).toBeInTheDocument();
    expect(screen.getByText("PENDING")).toBeInTheDocument();
    expect(screen.getByText("BLOCKED")).toBeInTheDocument();
    expect(screen.getByText("evil.example:443")).toBeInTheDocument();
    expect(screen.getByText("root directory missing")).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: /Jump to Acme Corp T-18/i }));
    expect(onJump).toHaveBeenCalledWith("sess-1");

    fireEvent.click(screen.getByRole("button", { name: /Stop Acme Corp T-18/i }));
    await waitFor(() => expect(onStop).toHaveBeenCalledWith("sess-1"));

    fireEvent.click(screen.getByRole("button", { name: /Approve git write wr-1/i }));
    await waitFor(() => expect(onDecide).toHaveBeenCalledWith("wr-1", "approve"));

    fireEvent.click(screen.getByRole("button", { name: /Deny git write wr-1/i }));
    await waitFor(() => expect(onDecide).toHaveBeenCalledWith("wr-1", "deny"));
  });
});

describe("ClientScreen", () => {
  it("edits profile, handles shared login warning, and creates ticket worktree", async () => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = String(input);
      if (url === "/api/clients/acme" && init?.method === "PUT") {
        return new Response(JSON.stringify({ client: SAMPLE_CLIENTS[0].profile }), { status: 200 });
      }
      if (url === "/api/clients/acme/login") {
        const body = JSON.parse(String(init?.body ?? "{}"));
        if (!body.confirm_shared) {
          return new Response(
            JSON.stringify({
              error: "shared login volume",
              shared_warning: {
                client_id: "acme",
                other_client_ids: ["beta"],
                harness: "claude",
                login_volume: "vol_acme_claude",
              },
            }),
            { status: 409 },
          );
        }
        return new Response(
          JSON.stringify({ session: { id: "login-1", client_id: "acme", state: "running" } }),
          { status: 201 },
        );
      }
      if (url === "/api/clients/acme/worktrees") {
        return new Response(
          JSON.stringify({ worktree: { path: "/clients/acme/.worktrees/T-18", rel_path: ".worktrees/T-18", branch: "feat/t-18" } }),
          { status: 201 },
        );
      }
      return new Response("{}", { status: 404 });
    });

    const onClientsChanged = vi.fn().mockResolvedValue(undefined);
    render(
      <ClientScreen
        clients={SAMPLE_CLIENTS}
        selectedClientId="acme"
        onSelectClientId={vi.fn()}
        onClientsChanged={onClientsChanged}
        onJumpSession={vi.fn()}
      />,
    );

    // Keyboard-accessible tabs & inputs
    const tab = screen.getByRole("tab", { name: /Acme Corp/i });
    expect(tab).toHaveAttribute("aria-selected", "true");
    tab.focus();
    expect(tab).toHaveFocus();

    fireEvent.change(screen.getByLabelText(/^Display Name$/i), { target: { value: "Acme Updated" } });
    fireEvent.click(screen.getByRole("button", { name: "SAVE PROFILE" }));
    await waitFor(() => expect(fetchMock).toHaveBeenCalledWith("/api/clients/acme", expect.objectContaining({ method: "PUT" })));

    // Trigger harness login -> 409 shared warning -> confirm
    fireEvent.click(screen.getByRole("button", { name: "TRIGGER HARNESS LOGIN" }));
    await screen.findByText(/SHARED VOLUME WARNING/i);
    fireEvent.click(screen.getByRole("button", { name: "CONFIRM SHARED LOGIN" }));
    await screen.findByText(/Login session started \(login-1\)/i);

    // Create worktree
    fireEvent.change(screen.getByLabelText(/^Ticket ID$/i), { target: { value: "T-18" } });
    fireEvent.change(screen.getByLabelText(/^Branch Name$/i), { target: { value: "feat/t-18" } });
    fireEvent.click(screen.getByRole("button", { name: "ADD WORKTREE" }));
    await screen.findByText(/Created worktree at \.worktrees\/T-18/i);
  });

  it("strips blank login_volumes on create/save and preserves feedback when selectedRecord refreshes", async () => {
    let postedBody: Record<string, unknown> | null = null;
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = String(input);
      if (url === "/api/clients" && init?.method === "POST") {
        postedBody = JSON.parse(String(init.body ?? "{}")) as Record<string, unknown>;
        return new Response(
          JSON.stringify({
            client: {
              ...SAMPLE_CLIENTS[0].profile,
              id: "delta",
              name: "Delta Co",
              login_volumes: {},
            },
          }),
          { status: 201 },
        );
      }
      if (url === "/api/clients/acme/login" && init?.method === "POST") {
        return new Response(
          JSON.stringify({ session: { id: "login-keep", client_id: "acme", state: "running" } }),
          { status: 201 },
        );
      }
      return new Response("{}", { status: 404 });
    });

    const onSelectClientId = vi.fn();
    const { rerender } = render(
      <ClientScreen
        clients={SAMPLE_CLIENTS}
        selectedClientId={null}
        onSelectClientId={onSelectClientId}
        onClientsChanged={vi.fn().mockResolvedValue(undefined)}
        onJumpSession={vi.fn()}
      />,
    );

    fireEvent.change(screen.getByLabelText(/^Client ID$/i), { target: { value: "delta" } });
    fireEvent.change(screen.getByLabelText(/^Display Name$/i), { target: { value: "Delta Co" } });
    fireEvent.change(screen.getByLabelText(/^Root Folder$/i), { target: { value: "/clients/delta" } });
    fireEvent.click(screen.getByRole("button", { name: /Advanced Configuration/i }));
    fireEvent.change(screen.getByLabelText(/^Claude Login Volume$/i), { target: { value: "   " } });
    fireEvent.click(screen.getByRole("button", { name: "CREATE CLIENT" }));

    await screen.findByText(/Saved client profile "delta"/i);
    expect(postedBody).not.toBeNull();
    expect((postedBody as unknown as { login_volumes: Record<string, string> }).login_volumes).toEqual({});

    // Refreshing selectedRecord for the same selectedClientId must preserve feedback and OPEN LOGIN SESSION button.
    rerender(
      <ClientScreen
        clients={structuredClone(SAMPLE_CLIENTS)}
        selectedClientId="acme"
        onSelectClientId={onSelectClientId}
        onClientsChanged={vi.fn().mockResolvedValue(undefined)}
        onJumpSession={vi.fn()}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "TRIGGER HARNESS LOGIN" }));
    await screen.findByRole("button", { name: "OPEN LOGIN SESSION" });

    rerender(
      <ClientScreen
        clients={structuredClone(SAMPLE_CLIENTS)}
        selectedClientId="acme"
        onSelectClientId={onSelectClientId}
        onClientsChanged={vi.fn().mockResolvedValue(undefined)}
        onJumpSession={vi.fn()}
      />,
    );
    expect(screen.getByText(/Login session started \(login-keep\)/i)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "OPEN LOGIN SESSION" })).toBeInTheDocument();
  });

  it("hydrates a broken client profile with null login_volumes without crashing", () => {
    const brokenWithNullVolumes: ClientRecord = {
      ...structuredClone(SAMPLE_CLIENTS[1]),
      profile: {
        ...structuredClone(SAMPLE_CLIENTS[1].profile),
        login_volumes: null as unknown as Record<string, string>,
      },
    };
    render(
      <ClientScreen
        clients={[brokenWithNullVolumes]}
        selectedClientId="harbor"
        onSelectClientId={vi.fn()}
        onClientsChanged={vi.fn()}
        onJumpSession={vi.fn()}
      />,
    );

    fireEvent.click(screen.getByRole("button", { name: /Advanced Configuration/i }));
    const claudeVol = screen.getByLabelText(/^Claude Login Volume$/i) as HTMLInputElement;
    const agyVol = screen.getByLabelText(/^Antigravity Login Volume$/i) as HTMLInputElement;
    expect(claudeVol.value).toBe("");
    expect(agyVol.value).toBe("");

    fireEvent.change(claudeVol, { target: { value: "vol_harbor_claude" } });
    expect(claudeVol.value).toBe("vol_harbor_claude");
  });
});

describe("SessionsScreen jumpToSessionId consumption", () => {
  it("calls onConsumeJump once jumpToSessionId is applied", async () => {
    const onConsumeJump = vi.fn();
    render(
      <SessionsScreen
        sessions={SAMPLE_SESSIONS}
        jumpToSessionId="sess-1"
        onConsumeJump={onConsumeJump}
      />,
    );
    await waitFor(() => expect(onConsumeJump).toHaveBeenCalledTimes(1));
  });
});

describe("App workspace error handling", () => {
  it("surfaces a workspace load error banner when API requests fail", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = String(input);
      if (url === "/api/engine") {
        return new Response(JSON.stringify({ status: "available", defaults: DEFAULT_ENGINE_CAPS }), { status: 200 });
      }
      return new Response(JSON.stringify({ error: "backend unavailable" }), { status: 503 });
    });

    render(<App />);
    const banner = await screen.findByTestId("workspace-error-banner");
    expect(banner).toHaveTextContent(/Failed to load/i);
  });

  it("surfaces workspace-error-banner on partial failure when /api/clients succeeds and /api/egress/blocked fails", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = String(input);
      if (url === "/api/engine") {
        return new Response(JSON.stringify({ status: "available", defaults: DEFAULT_ENGINE_CAPS }), { status: 200 });
      }
      if (url === "/api/clients") {
        return new Response(JSON.stringify({ clients: [SAMPLE_CLIENTS[0]] }), { status: 200 });
      }
      if (url === "/api/sessions") {
        return new Response(JSON.stringify({ sessions: [] }), { status: 200 });
      }
      if (url === "/api/broker/pending") {
        return new Response(JSON.stringify({ requests: [] }), { status: 200 });
      }
      if (url === "/api/egress/blocked") {
        return new Response(JSON.stringify({ error: "proxy down" }), { status: 503 });
      }
      return new Response("{}", { status: 404 });
    });

    render(<App />);
    const banner = await screen.findByTestId("workspace-error-banner");
    expect(banner).toHaveTextContent(/blocked hosts: proxy down/i);
  });

  it("preserves selection and feedback when creating a new client whose ID sorts after existing clients", async () => {
    const zetaRecord: ClientRecord = {
      profile: {
        ...structuredClone(SAMPLE_CLIENTS[0].profile),
        id: "zeta",
        name: "Zeta Corp",
        root: "/clients/zeta",
      },
      broken: false,
    };
    let created = false;
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = String(input);
      if (url === "/api/engine") {
        return new Response(JSON.stringify({ status: "available", defaults: DEFAULT_ENGINE_CAPS }), { status: 200 });
      }
      if (url === "/api/clients" && (!init?.method || init.method === "GET")) {
        return new Response(
          JSON.stringify({ clients: created ? [SAMPLE_CLIENTS[0], zetaRecord] : [SAMPLE_CLIENTS[0]] }),
          { status: 200 },
        );
      }
      if (url === "/api/clients" && init?.method === "POST") {
        created = true;
        return new Response(JSON.stringify({ client: zetaRecord.profile }), { status: 201 });
      }
      if (url === "/api/sessions") {
        return new Response(JSON.stringify({ sessions: [] }), { status: 200 });
      }
      if (url === "/api/broker/pending") {
        return new Response(JSON.stringify({ requests: [] }), { status: 200 });
      }
      if (url === "/api/egress/blocked") {
        return new Response(JSON.stringify({ events: [] }), { status: 200 });
      }
      return new Response("{}", { status: 404 });
    });

    render(<App />);
    await screen.findAllByText("Acme Corp");

    fireEvent.click(screen.getByRole("button", { name: /Projects and repos/i }));
    fireEvent.click(screen.getByRole("button", { name: "NEW CLIENT" }));

    fireEvent.change(screen.getByLabelText(/^Client ID$/i), { target: { value: "zeta" } });
    fireEvent.change(screen.getByLabelText(/^Display Name$/i), { target: { value: "Zeta Corp" } });
    fireEvent.change(screen.getByLabelText(/^Root Folder$/i), { target: { value: "/clients/zeta" } });
    fireEvent.click(screen.getByRole("button", { name: "CREATE CLIENT" }));

    await screen.findByText(/Saved client profile "zeta"/i);
    const zetaTab = screen.getByRole("tab", { name: /Zeta Corp/i });
    expect(zetaTab).toHaveAttribute("aria-selected", "true");
  });
});

describe("SettingsScreen", () => {
  it("renders discovered engine, default caps, and read-only audit table without edit/delete controls", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(
      new Response(
        JSON.stringify({
          events: [
            {
              id: 7,
              ts: "2026-12-25T10:00:00Z",
              kind: "broker.decision",
              client_id: "acme",
              session_id: "sess-1",
              actor: "operator",
              summary: "approved push",
            },
          ],
        }),
        { status: 200 },
      ),
    );

    render(
      <SettingsScreen
        engine={{
          status: { status: "available", engineName: "Docker Desktop", version: "27.1.0" },
          kind: "docker-desktop",
          version: "27.1.0",
          os: "darwin",
          arch: "arm64",
          socketPath: "/var/run/docker.sock",
          totalMemoryBytes: 8 * 1024 * 1024 * 1024,
          defaults: DEFAULT_ENGINE_CAPS,
        }}
        onRefreshEngine={vi.fn()}
      />,
    );

    expect(screen.getByTestId("engine-status-badge")).toHaveTextContent("AVAILABLE");
    expect(screen.getByText("Docker Desktop")).toBeInTheDocument();
    expect(screen.getByText("27.1.0")).toBeInTheDocument();
    expect(screen.getByText("8.0 GB")).toBeInTheDocument();
    expect(screen.getByText("2048 MB")).toBeInTheDocument();

    const auditCard = screen.getByTestId("audit-table-card");
    await within(auditCard).findByText("approved push");
    expect(within(auditCard).queryByRole("button", { name: /delete|edit|remove/i })).toBeNull();
  });
});

describe("Remediation UI controls and terminology", () => {
  it("renders Factory nav heading (no Workspace), no T-18 placeholder text, and RESTART on lost sessions", async () => {
    const onRestart = vi.fn().mockResolvedValue(undefined);
    const lostSession: SessionInfo = { ...SAMPLE_SESSIONS[0], id: "sess-lost", status: "lost" };
    render(
      <OverviewScreen
        clients={SAMPLE_CLIENTS}
        sessions={[lostSession]}
        pendingWrites={[]}
        blockedHosts={[]}
        onJumpSession={vi.fn()}
        onStopSession={vi.fn().mockResolvedValue(undefined)}
        onRestartSession={onRestart}
        onDecideWrite={vi.fn().mockResolvedValue(undefined)}
        onSelectClient={vi.fn()}
        onRefresh={vi.fn()}
      />,
    );
    expect(screen.getByText("LOST")).toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: /Restart Acme Corp T-18/i }));
    await waitFor(() => expect(onRestart).toHaveBeenCalledWith("sess-lost"));
  });

  it("shows DELETE CLIENT, Dependencies, and Secrets controls on ClientScreen and acf-login placeholders", () => {
    const onDelete = vi.fn().mockResolvedValue(undefined);
    render(
      <ClientScreen
        clients={SAMPLE_CLIENTS}
        selectedClientId="acme"
        onSelectClientId={vi.fn()}
        onClientsChanged={vi.fn()}
        onDeleteClient={onDelete}
        onJumpSession={vi.fn()}
      />,
    );
    expect(screen.getByRole("button", { name: "DELETE CLIENT" })).toBeInTheDocument();
    expect(screen.queryByTestId("client-advanced-config")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /Advanced Configuration/i }));
    expect(screen.getByLabelText(/^Host Ports/i)).toBeInTheDocument();
    expect(screen.getByLabelText(/^External TCP/i)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "ADD SERVICE" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "SAVE SECRET" })).toBeInTheDocument();
    expect(screen.getByPlaceholderText("acf-login-claude-acme")).toBeInTheDocument();
    expect(screen.getByPlaceholderText("acf-login-agy-acme")).toBeInTheDocument();
  });

  it("supports Minimal vs Advanced defaults, color picker sync, auto-slug ID, harness allowlist switch, and help tooltips", async () => {
    let postedBody: Record<string, unknown> | null = null;
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = String(input);
      if (url === "/api/clients" && init?.method === "POST") {
        postedBody = JSON.parse(String(init.body ?? "{}")) as Record<string, unknown>;
        return new Response(
          JSON.stringify({
            client: {
              ...SAMPLE_CLIENTS[0].profile,
              id: "bright-labs",
              name: "Bright Labs",
              color: "#11AA55",
              root: "/clients/bright",
            },
          }),
          { status: 201 },
        );
      }
      return new Response("{}", { status: 404 });
    });

    render(
      <ClientScreen
        clients={[]}
        selectedClientId={null}
        onSelectClientId={vi.fn()}
        onClientsChanged={vi.fn().mockResolvedValue(undefined)}
        onJumpSession={vi.fn()}
      />,
    );

    // Minimal shown, Advanced collapsed by default.
    expect(screen.getByTestId("client-minimal-config")).toBeInTheDocument();
    expect(screen.queryByTestId("client-advanced-config")).toBeNull();

    // Help tooltip toggles on click and closes on Escape.
    const helpBtn = screen.getByRole("button", { name: "Help: Root Folder" });
    fireEvent.click(helpBtn);
    expect(screen.getByRole("tooltip")).toHaveTextContent(/Absolute host directory mounted at \/work/i);
    fireEvent.keyDown(helpBtn, { key: "Escape" });
    expect(screen.queryByRole("tooltip")).toBeNull();

    // Auto-slug Client ID from Display Name.
    fireEvent.change(screen.getByLabelText("Display Name"), { target: { value: "Bright Labs!" } });
    expect((screen.getByLabelText("Client ID") as HTMLInputElement).value).toBe("bright-labs");

    // Color picker synced with hex text input.
    const picker = screen.getByLabelText("Swatch Color") as HTMLInputElement;
    const hexInput = screen.getByLabelText("Swatch Color hex") as HTMLInputElement;
    expect(picker.type).toBe("color");
    fireEvent.change(picker, { target: { value: "#11aa55" } });
    expect(hexInput.value).toBe("#11AA55");

    // Switching Default Harness updates default allowlist when Advanced is opened.
    fireEvent.change(screen.getByLabelText("Default Harness"), { target: { value: "agy" } });
    fireEvent.click(screen.getByRole("button", { name: /Advanced Configuration/i }));
    expect((screen.getByLabelText("Default Base Image") as HTMLInputElement).value).toBe("acf-factory-harness:local");
    expect((screen.getByLabelText(/^Egress Allowlist/i) as HTMLTextAreaElement).value).toContain("accounts.google.com:443");

    // Save posts synced color, auto-slugged ID, pre-filled base image, and agy allowlist.
    fireEvent.change(screen.getByLabelText("Root Folder"), { target: { value: "/clients/bright" } });
    fireEvent.click(screen.getByRole("button", { name: "CREATE CLIENT" }));
    await screen.findByText(/Saved client profile "bright-labs"/i);
    expect(postedBody).toMatchObject({
      id: "bright-labs",
      color: "#11AA55",
      default_harness: "agy",
      default_base_image: "acf-factory-harness:local",
    });
    expect((postedBody as unknown as { allowlist: string[] }).allowlist).toContain("accounts.google.com:443");
  });

  it("hides redundant NEW CLIENT button when empty, focuses Display Name on NEW CLIENT when populated, and trims fields", async () => {
    let postedBody: Record<string, unknown> | null = null;
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      if (String(input) === "/api/clients" && init?.method === "POST") {
        postedBody = JSON.parse(String(init.body ?? "{}")) as Record<string, unknown>;
        return new Response(
          JSON.stringify({
            client: { ...SAMPLE_CLIENTS[0].profile, id: "trimmed-co", name: "Trimmed Co", root: "/clients/trimmed" },
          }),
          { status: 201 },
        );
      }
      return new Response("{}", { status: 404 });
    });

    const { unmount } = render(
      <ClientScreen
        clients={[]}
        selectedClientId={null}
        onSelectClientId={vi.fn()}
        onClientsChanged={vi.fn().mockResolvedValue(undefined)}
        onJumpSession={vi.fn()}
      />,
    );
    expect(screen.queryByRole("button", { name: "NEW CLIENT" })).toBeNull();
    expect(screen.getByRole("button", { name: "CREATE CLIENT" })).toBeInTheDocument();
    fireEvent.change(screen.getByLabelText("Display Name"), { target: { value: "  Trimmed Co  " } });
    fireEvent.change(screen.getByLabelText("Client ID"), { target: { value: "  trimmed-co  " } });
    fireEvent.change(screen.getByLabelText("Root Folder"), { target: { value: "  /clients/trimmed  " } });
    fireEvent.click(screen.getByRole("button", { name: "CREATE CLIENT" }));
    await screen.findByText(/Saved client profile "trimmed-co"/i);
    expect(postedBody).toMatchObject({ id: "trimmed-co", name: "Trimmed Co", root: "/clients/trimmed" });
    unmount();

    const onSelectClientId = vi.fn();
    render(
      <ClientScreen
        clients={SAMPLE_CLIENTS}
        selectedClientId="acme"
        onSelectClientId={onSelectClientId}
        onClientsChanged={vi.fn()}
        onJumpSession={vi.fn()}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "NEW CLIENT" }));
    expect(onSelectClientId).toHaveBeenCalledWith(null);
    await waitFor(() => expect(screen.getByLabelText("Display Name")).toHaveFocus());
    expect((screen.getByLabelText("Display Name") as HTMLInputElement).value).toBe("");
  });

  it("OverviewScreen shows CREATE CLIENT PROFILE when empty and calls onCreateClient", () => {
    const onCreateClient = vi.fn();
    render(
      <OverviewScreen
        clients={[]}
        sessions={[]}
        pendingWrites={[]}
        blockedHosts={[]}
        onJumpSession={vi.fn()}
        onStopSession={vi.fn().mockResolvedValue(undefined)}
        onDecideWrite={vi.fn().mockResolvedValue(undefined)}
        onSelectClient={vi.fn()}
        onCreateClient={onCreateClient}
        onRefresh={vi.fn()}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: "CREATE CLIENT PROFILE" }));
    expect(onCreateClient).toHaveBeenCalledTimes(1);
  });

  it("supports native folder picker (select + cancel) and subfolder scanning with git/plain-folder detection", async () => {
    let pickCalls = 0;
    const fetchMock = vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = String(input);
      if (url === "/api/fs/pick-folder" && init?.method === "POST") {
        pickCalls++;
        if (pickCalls === 1) {
          return new Response(JSON.stringify({ path: "/Users/dev/clients/Northwind", cancelled: false }), { status: 200 });
        }
        return new Response(JSON.stringify({ cancelled: true }), { status: 200 });
      }
      if (url === "/api/fs/subfolders" && init?.method === "POST") {
        return new Response(
          JSON.stringify({
            root: "/Users/dev/clients/Northwind",
            root_kind: "plain-folder",
            subfolders: [
              { name: "billing-api", path: "billing-api", kind: "git" },
              { name: "notes", path: "notes", kind: "plain-folder" },
            ],
          }),
          { status: 200 },
        );
      }
      return new Response("{}", { status: 404 });
    });

    render(
      <ClientScreen
        clients={[]}
        selectedClientId={null}
        onSelectClientId={vi.fn()}
        onClientsChanged={vi.fn()}
        onJumpSession={vi.fn()}
      />,
    );

    // Selecting a root folder fills Root Folder, Display Name, and Client ID.
    fireEvent.click(screen.getByRole("button", { name: "Browse Root Folder" }));
    await waitFor(() =>
      expect((screen.getByLabelText("Root Folder") as HTMLInputElement).value).toBe("/Users/dev/clients/Northwind"),
    );
    expect((screen.getByLabelText("Display Name") as HTMLInputElement).value).toBe("Northwind");
    expect((screen.getByLabelText("Client ID") as HTMLInputElement).value).toBe("northwind");

    // Cancelling leaves fields untouched and shows no error.
    fireEvent.click(screen.getByRole("button", { name: "Browse Root Folder" }));
    await waitFor(() => expect(pickCalls).toBe(2));
    expect((screen.getByLabelText("Root Folder") as HTMLInputElement).value).toBe("/Users/dev/clients/Northwind");
    expect(screen.queryByRole("alert")).toBeNull();

    // Scanning subfolders populates git/plain-folder entries and ADD appends them.
    fireEvent.click(screen.getByRole("button", { name: /Advanced Configuration/i }));
    fireEvent.click(screen.getByRole("button", { name: "SCAN SUBFOLDERS" }));
    const list = await screen.findByTestId("discovered-subfolders");
    expect(within(list).getByText("billing-api")).toBeInTheDocument();
    expect(within(list).getByText("GIT")).toBeInTheDocument();
    expect(within(list).getByText("notes")).toBeInTheDocument();
    expect(within(list).getAllByText("PLAIN-FOLDER").length).toBeGreaterThanOrEqual(1);

    fireEvent.click(screen.getByRole("button", { name: "Add subfolder billing-api" }));
    expect((screen.getByLabelText("Repo Name") as HTMLInputElement).value).toBe("billing-api");
    expect((screen.getByLabelText("Relative Path") as HTMLInputElement).value).toBe("billing-api");
    expect((screen.getByLabelText("Kind") as HTMLSelectElement).value).toBe("git");
    expect(screen.getByRole("button", { name: "Add subfolder billing-api" })).toBeDisabled();
    expect(fetchMock).toHaveBeenCalledWith("/api/fs/subfolders", expect.objectContaining({ method: "POST" }));
  });

  it("uses Factory heading and removes T-18 placeholder copy in App shell", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = String(input);
      if (url === "/api/engine") return new Response(JSON.stringify({ status: "available", defaults: DEFAULT_ENGINE_CAPS }), { status: 200 });
      if (url === "/api/clients") return new Response(JSON.stringify({ clients: [] }), { status: 200 });
      if (url === "/api/sessions") return new Response(JSON.stringify({ sessions: [] }), { status: 200 });
      if (url === "/api/broker/pending") return new Response(JSON.stringify({ requests: [] }), { status: 200 });
      if (url === "/api/egress/blocked") return new Response(JSON.stringify({ events: [] }), { status: 200 });
      if (url === "/api/inbox") return new Response(JSON.stringify({ items: [] }), { status: 200 });
      return new Response("{}", { status: 404 });
    });
    render(<App />);
    const nav = await screen.findByRole("navigation", { name: "Factory" });
    expect(within(nav).getByText("Factory")).toBeInTheDocument();
    expect(within(nav).queryByText("Workspace")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: /Knowledge/i }));
    expect(await screen.findByTestId("knowledge-screen")).toBeInTheDocument();
    expect(screen.queryByText(/out of scope for T-18/i)).toBeNull();
  });

  it("fails closed on invalid host_ports without calling saveClientProfile", async () => {
    const fetchMock = vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response(JSON.stringify({ names: [] }), { status: 200 }));
    render(
      <ClientScreen
        clients={SAMPLE_CLIENTS}
        selectedClientId="acme"
        onSelectClientId={vi.fn()}
        onClientsChanged={vi.fn()}
        onJumpSession={vi.fn()}
      />,
    );
    fireEvent.click(screen.getByRole("button", { name: /Advanced Configuration/i }));
    const hpInput = screen.getByLabelText(/^Host Ports/i);
    for (const bad of ["5432, abc", "0", "70000", "5432, 80.5"]) {
      fetchMock.mockClear();
      fireEvent.change(hpInput, { target: { value: bad } });
      fireEvent.click(screen.getByRole("button", { name: "SAVE PROFILE" }));
      const alert = await screen.findByRole("alert");
      expect(alert).toHaveTextContent(/Invalid host port/i);
      expect(fetchMock).not.toHaveBeenCalledWith("/api/clients/acme", expect.objectContaining({ method: "PUT" }));
    }
  });
});
