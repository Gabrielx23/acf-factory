export type SessionStatus = "running" | "needs_input" | "idle" | "stopped" | "lost" | "error";

export type HarnessName = "Claude Code" | "Antigravity";

export interface SessionInfo {
  id: string;
  clientId: string;
  clientName: string;
  clientColor: string;
  harness: HarnessName | string;
  ticket: string;
  repoName: string;
  status: SessionStatus;
  memoryLabel?: string;
  networkLabel?: string;
}

export interface ClientSummary {
  id: string;
  name: string;
  color: string;
  harness: string;
  accountLabel: string;
  activeSessions: number;
}

export type Breakpoint = "desktop" | "tablet" | "mobile";

export type LayoutMode = 1 | 2 | 4;

export interface EngineStatus {
  status: "loading" | "available" | "unavailable" | "refused" | "error";
  engineName?: string;
  version?: string;
  detail?: string;
}
