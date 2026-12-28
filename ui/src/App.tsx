import { useCallback, useEffect, useMemo, useState } from "react";
import { fetchInbox, type InboxItem } from "./api/acf";
import {
  DEFAULT_ENGINE_CAPS,
  decidePendingWrite,
  deleteClient,
  fetchBlockedHosts,
  fetchClients,
  fetchEngineDetails,
  fetchPendingWrites,
  fetchSessions,
  restartSession,
  startSession,
  stopSession,
  type BlockedHostEvent,
  type ClientRecord,
  type EngineDetails,
  type PendingGitWrite,
  type StartSessionInput,
} from "./api/client";
import { AppShell, type NavSection } from "./components/AppShell";
import { BlueprintsScreen } from "./components/BlueprintsScreen";
import { ClientScreen } from "./components/ClientScreen";
import { DecisionsScreen } from "./components/DecisionsScreen";
import { KnowledgeScreen } from "./components/KnowledgeScreen";
import { OverviewScreen } from "./components/OverviewScreen";
import { PipelinesScreen } from "./components/PipelinesScreen";
import { SessionsScreen } from "./components/SessionsScreen";
import { SettingsScreen } from "./components/SettingsScreen";
import type { ClientSummary, SessionInfo } from "./sessions/types";

export function App() {
  const [activeNav, setActiveNav] = useState<NavSection>("overview");
  const [clients, setClients] = useState<ClientRecord[]>([]);
  const [selectedClientId, setSelectedClientId] = useState<string | null>(null);
  const [sessions, setSessions] = useState<SessionInfo[]>([]);
  const [pendingWrites, setPendingWrites] = useState<PendingGitWrite[]>([]);
  const [blockedHosts, setBlockedHosts] = useState<BlockedHostEvent[]>([]);
  const [inboxItems, setInboxItems] = useState<InboxItem[]>([]);
  const [workspaceError, setWorkspaceError] = useState<string | null>(null);
  const [jumpToSessionId, setJumpToSessionId] = useState<string | null>(null);
  const [engineDetails, setEngineDetails] = useState<EngineDetails>({
    status: { status: "loading" },
    defaults: DEFAULT_ENGINE_CAPS,
  });

  const refreshEngine = useCallback(async () => {
    try {
      const details = await fetchEngineDetails();
      setEngineDetails(details);
    } catch {
      setEngineDetails({
        status: { status: "error", detail: "Backend unreachable" },
        defaults: DEFAULT_ENGINE_CAPS,
      });
    }
  }, []);

  const refreshWorkspace = useCallback(async (preferredClientId?: string) => {
    const results = await Promise.allSettled([
      fetchClients(),
      fetchSessions(),
      fetchPendingWrites(),
      fetchBlockedHosts(),
      fetchInbox(),
    ]);
    const labels = ["clients", "sessions", "pending writes", "blocked hosts", "inbox"];
    const errors: string[] = [];
    results.forEach((res, idx) => {
      if (res.status === "rejected") {
        const msg = res.reason instanceof Error ? res.reason.message : "request failed";
        errors.push(`${labels[idx]}: ${msg}`);
      }
    });
    if (results[0].status === "fulfilled") {
      const clientList = results[0].value;
      setClients(clientList);
      setSelectedClientId((curr) => {
        const target = preferredClientId ?? curr;
        if (target && clientList.some((c) => c.profile.id === target)) {
          return target;
        }
        return clientList[0]?.profile.id ?? null;
      });
    }
    if (results[1].status === "fulfilled") {
      setSessions(results[1].value);
    }
    if (results[2].status === "fulfilled") {
      setPendingWrites(results[2].value);
    }
    if (results[3].status === "fulfilled") {
      setBlockedHosts(results[3].value);
    }
    if (results[4].status === "fulfilled") {
      setInboxItems(results[4].value);
    }
    setWorkspaceError(errors.length > 0 ? `Failed to load ${errors.join("; ")}` : null);
  }, []);

  useEffect(() => {
    void refreshEngine();
    void refreshWorkspace();
  }, [refreshEngine, refreshWorkspace]);

  const activeSessions = useMemo(
    () => sessions.filter((s) => s.status !== "stopped"),
    [sessions],
  );

  const sidebarClients: ClientSummary[] = useMemo(() => {
    return clients.map((rec) => ({
      id: rec.profile.id,
      name: rec.profile.name,
      color: rec.profile.color || "#FFD600",
      harness: rec.profile.default_harness,
      accountLabel: rec.broken ? "broken" : `${rec.profile.projects?.length ?? 0} repos`,
      activeSessions: sessions.filter((s) => s.clientId === rec.profile.id && s.status !== "stopped" && s.status !== "lost").length,
    }));
  }, [clients, sessions]);

  const handleJumpSession = useCallback((sessionId: string) => {
    setJumpToSessionId(sessionId);
    setActiveNav("sessions");
  }, []);

  const handleConsumeJump = useCallback(() => {
    setJumpToSessionId(null);
  }, []);

  const handleSelectNav = useCallback((nav: NavSection) => {
    if (nav !== "sessions") {
      setJumpToSessionId(null);
    }
    setActiveNav(nav);
  }, []);

  const handleStartSession = useCallback(
    async (input: StartSessionInput) => {
      const created = await startSession(input);
      await refreshWorkspace();
      handleJumpSession(created.id);
      return created;
    },
    [refreshWorkspace, handleJumpSession],
  );

  const handleStopSession = useCallback(
    async (sessionId: string) => {
      await stopSession(sessionId);
      await refreshWorkspace();
    },
    [refreshWorkspace],
  );

  const handleRestartSession = useCallback(
    async (sessionId: string) => {
      const created = await restartSession(sessionId);
      await refreshWorkspace();
      handleJumpSession(created.id);
      return created;
    },
    [refreshWorkspace, handleJumpSession],
  );

  const handleDeleteClient = useCallback(
    async (clientId: string) => {
      await deleteClient(clientId);
      setSelectedClientId(null);
      await refreshWorkspace();
    },
    [refreshWorkspace],
  );

  const handleDecideWrite = useCallback(
    async (id: string, decision: "approve" | "deny") => {
      await decidePendingWrite(id, decision);
      await refreshWorkspace();
    },
    [refreshWorkspace],
  );

  const handleSelectClient = useCallback((clientId: string) => {
    setSelectedClientId(clientId);
    setActiveNav("projects");
  }, []);

  const handleCreateClient = useCallback(() => {
    setSelectedClientId(null);
    setActiveNav("projects");
  }, []);

  const handleJumpInboxItem = useCallback((item: InboxItem) => {
    if (item.client_id) setSelectedClientId(item.client_id);
    switch (item.screen) {
      case "decisions":
      case "knowledge":
      case "blueprints":
      case "pipelines":
      case "projects":
      case "overview":
        setActiveNav(item.screen);
        break;
      default:
        setActiveNav("overview");
    }
  }, []);

  return (
    <AppShell
      activeNav={activeNav}
      onSelectNav={handleSelectNav}
      clients={sidebarClients}
      onCreateClient={handleCreateClient}
      onSelectClient={handleSelectClient}
      activeSessionsCount={sessions.filter((s) => s.status !== "stopped" && s.status !== "lost").length}
      engineStatus={engineDetails.status}
    >
      {workspaceError ? (
        <div className="acf-banner acf-banner--error" role="alert" data-testid="workspace-error-banner">
          <span>{workspaceError}</span>
          <button type="button" className="acf-btn" onClick={() => void refreshWorkspace()}>
            RETRY
          </button>
        </div>
      ) : null}
      {activeNav === "overview" ? (
        <OverviewScreen
          clients={clients}
          sessions={sessions}
          pendingWrites={pendingWrites}
          blockedHosts={blockedHosts}
          inboxItems={inboxItems}
          onJumpInboxItem={handleJumpInboxItem}
          onJumpSession={handleJumpSession}
          onStartSession={handleStartSession}
          onStopSession={handleStopSession}
          onRestartSession={handleRestartSession}
          onDecideWrite={handleDecideWrite}
          onSelectClient={handleSelectClient}
          onCreateClient={handleCreateClient}
          onRefresh={() => void refreshWorkspace()}
        />
      ) : activeNav === "sessions" ? (
        <SessionsScreen
          sessions={activeSessions}
          clients={clients}
          onStartSession={handleStartSession}
          onStopSession={handleStopSession}
          onRestartSession={handleRestartSession}
          jumpToSessionId={jumpToSessionId}
          onConsumeJump={handleConsumeJump}
        />
      ) : activeNav === "projects" ? (
        <ClientScreen
          clients={clients}
          selectedClientId={selectedClientId}
          onSelectClientId={setSelectedClientId}
          onClientsChanged={refreshWorkspace}
          onDeleteClient={handleDeleteClient}
          onStartSession={handleStartSession}
          onJumpSession={handleJumpSession}
        />
      ) : activeNav === "knowledge" ? (
        <KnowledgeScreen
          clients={clients}
          sessions={sessions}
          initialClientId={selectedClientId}
          onJumpSession={handleJumpSession}
          onCreateClient={handleCreateClient}
        />
      ) : activeNav === "decisions" ? (
        <DecisionsScreen
          clients={clients}
          initialClientId={selectedClientId}
          onJumpSession={handleJumpSession}
          onCreateClient={handleCreateClient}
        />
      ) : activeNav === "blueprints" ? (
        <BlueprintsScreen
          clients={clients}
          initialClientId={selectedClientId}
          onStartSession={handleStartSession}
          onJumpSession={handleJumpSession}
          onCreateClient={handleCreateClient}
        />
      ) : activeNav === "pipelines" ? (
        <PipelinesScreen
          clients={clients}
          sessions={sessions}
          initialClientId={selectedClientId}
          onJumpSession={handleJumpSession}
          onCreateClient={handleCreateClient}
        />
      ) : (
        <SettingsScreen engine={engineDetails} onRefreshEngine={() => void refreshEngine()} />
      )}
    </AppShell>
  );
}
