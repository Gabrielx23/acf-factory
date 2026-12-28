import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { SessionInfo } from "../sessions/types";
import { SessionsScreen } from "./SessionsScreen";

const SAMPLE_SESSIONS: SessionInfo[] = [
  {
    id: "s1",
    clientId: "northwind",
    clientName: "Northwind",
    clientColor: "#FFD600",
    harness: "Claude Code",
    ticket: "NW-41",
    repoName: "claims-api",
    status: "running",
    memoryLabel: "412 MB / 2 GB",
    networkLabel: "net northwind-internal",
  },
  {
    id: "s2",
    clientId: "harbor",
    clientName: "Harbor",
    clientColor: "#FF7A1A",
    harness: "Antigravity",
    ticket: "HA-31",
    repoName: "web-app",
    status: "needs_input",
  },
  {
    id: "s3",
    clientId: "northwind",
    clientName: "Northwind",
    clientColor: "#FFD600",
    harness: "Claude Code",
    ticket: "NW-43",
    repoName: "broker-portal",
    status: "idle",
  },
  {
    id: "s4",
    clientId: "lumen",
    clientName: "Lumen",
    clientColor: "#5B7CFF",
    harness: "Claude Code",
    ticket: "LR-9",
    repoName: "storefront",
    status: "running",
  },
  {
    id: "s5",
    clientId: "lumen",
    clientName: "Lumen",
    clientColor: "#5B7CFF",
    harness: "Antigravity",
    ticket: "LR-12",
    repoName: "checkout",
    status: "stopped",
  },
];

describe("SessionsScreen", () => {
  it("renders up to 4 split panes on desktop and shows identity frames", () => {
    render(<SessionsScreen sessions={SAMPLE_SESSIONS} viewportWidth={1440} />);

    expect(screen.getAllByTestId(/^terminal-pane-/)).toHaveLength(4);
    expect(screen.getByTestId("terminal-pane-s1")).toHaveAttribute("data-focused", "true");
    expect(screen.getByTestId("client-color-s2")).toHaveStyle({ backgroundColor: "#FF7A1A" });
    expect(screen.getByTestId("status-badge-s2")).toHaveTextContent("NEEDS INPUT");
    expect(screen.getByTestId("identity-frame-s2")).toHaveTextContent("Antigravity · HA-31 · web-app");
  });

  it("clamps panes at tablet (2) and mobile (1) breakpoints", () => {
    const { rerender } = render(<SessionsScreen sessions={SAMPLE_SESSIONS} viewportWidth={1000} />);
    expect(screen.getByTestId("sessions-screen")).toHaveAttribute("data-breakpoint", "tablet");
    expect(screen.getAllByTestId(/^terminal-pane-/)).toHaveLength(2);
    expect(screen.getByRole("button", { name: "4 PANES" })).toBeDisabled();

    rerender(<SessionsScreen sessions={SAMPLE_SESSIONS} viewportWidth={500} />);
    expect(screen.getByTestId("sessions-screen")).toHaveAttribute("data-breakpoint", "mobile");
    expect(screen.getAllByTestId(/^terminal-pane-/)).toHaveLength(1);
    expect(screen.getByRole("button", { name: "2 PANES" })).toBeDisabled();
  });

  it("toggles focus mode and restores multi-pane layout", () => {
    render(<SessionsScreen sessions={SAMPLE_SESSIONS} viewportWidth={1440} />);
    expect(screen.getAllByTestId(/^terminal-pane-/)).toHaveLength(4);

    fireEvent.click(screen.getByRole("button", { name: /Focus Harbor/i }));
    expect(screen.getAllByTestId(/^terminal-pane-/)).toHaveLength(1);
    expect(screen.getByTestId("terminal-pane-s2")).toHaveAttribute("data-focused", "true");

    fireEvent.click(screen.getByRole("button", { name: "EXIT FOCUS" }));
    expect(screen.getAllByTestId(/^terminal-pane-/)).toHaveLength(4);
  });

  it("supports drag-to-rearrange panes", () => {
    render(<SessionsScreen sessions={SAMPLE_SESSIONS} viewportWidth={1440} />);
    const before = screen.getAllByTestId(/^terminal-pane-/).map((el) => el.getAttribute("data-testid"));
    expect(before).toEqual([
      "terminal-pane-s1",
      "terminal-pane-s2",
      "terminal-pane-s3",
      "terminal-pane-s4",
    ]);

    fireEvent.dragStart(screen.getByTestId("identity-frame-s1"));
    fireEvent.drop(screen.getByTestId("terminal-pane-s3"));

    const after = screen.getAllByTestId(/^terminal-pane-/).map((el) => el.getAttribute("data-testid"));
    expect(after).toEqual([
      "terminal-pane-s2",
      "terminal-pane-s3",
      "terminal-pane-s1",
      "terminal-pane-s4",
    ]);
  });

  it("handles Cmd+K / Ctrl+K command prefix without intercepting Ctrl+C or Esc", () => {
    render(<SessionsScreen sessions={SAMPLE_SESSIONS} viewportWidth={1440} isMacOverride={true} />);

    // Ctrl+C must NOT trigger prefix banner.
    fireEvent.keyDown(window, { key: "c", ctrlKey: true });
    expect(screen.queryByTestId("prefix-banner")).not.toBeInTheDocument();

    // Esc without prefix must NOT trigger prefix banner.
    fireEvent.keyDown(window, { key: "Escape" });
    expect(screen.queryByTestId("prefix-banner")).not.toBeInTheDocument();

    // Cmd+K triggers prefix banner, then 'f' toggles focus mode.
    fireEvent.keyDown(window, { key: "k", metaKey: true });
    expect(screen.getByTestId("prefix-banner")).toBeInTheDocument();

    fireEvent.keyDown(window, { key: "f" });
    expect(screen.queryByTestId("prefix-banner")).not.toBeInTheDocument();
    expect(screen.getAllByTestId(/^terminal-pane-/)).toHaveLength(1);
  });

  it("populates panes when sessions arrive asynchronously after initial empty render", () => {
    const { rerender } = render(<SessionsScreen sessions={[]} viewportWidth={1440} />);
    expect(screen.getByTestId("sessions-empty")).toBeInTheDocument();
    expect(screen.queryAllByTestId(/^terminal-pane-/)).toHaveLength(0);

    rerender(<SessionsScreen sessions={SAMPLE_SESSIONS} viewportWidth={1440} />);
    expect(screen.queryByTestId("sessions-empty")).not.toBeInTheDocument();
    expect(screen.getAllByTestId(/^terminal-pane-/)).toHaveLength(4);
    expect(screen.getByTestId("terminal-pane-s1")).toHaveAttribute("data-focused", "true");
  });

  it("prunes removed sessions from paneIds so selecting a new tab does not evict live panes", () => {
    const { rerender } = render(<SessionsScreen sessions={SAMPLE_SESSIONS} viewportWidth={1440} />);
    expect(screen.getAllByTestId(/^terminal-pane-/)).toHaveLength(4);

    // Remove s1 and s2; s3 and s4 remain open.
    rerender(<SessionsScreen sessions={SAMPLE_SESSIONS.slice(2)} viewportWidth={1440} />);
    expect(screen.getAllByTestId(/^terminal-pane-/)).toHaveLength(2);

    // Selecting s5 tab should fill a freed slot rather than evicting s4.
    fireEvent.click(screen.getByRole("tab", { name: /Lumen · LR-12/i }));
    const openIds = screen.getAllByTestId(/^terminal-pane-/).map((el) => el.getAttribute("data-testid"));
    expect(openIds).toEqual(["terminal-pane-s3", "terminal-pane-s4", "terminal-pane-s5"]);
  });

  it("re-seeds panes when sessions drop to empty and new sessions later arrive", () => {
    const { rerender } = render(<SessionsScreen sessions={SAMPLE_SESSIONS} viewportWidth={1440} />);
    expect(screen.getAllByTestId(/^terminal-pane-/)).toHaveLength(4);

    rerender(<SessionsScreen sessions={[]} viewportWidth={1440} />);
    expect(screen.getByTestId("sessions-empty")).toBeInTheDocument();
    expect(screen.queryAllByTestId(/^terminal-pane-/)).toHaveLength(0);

    rerender(<SessionsScreen sessions={SAMPLE_SESSIONS.slice(2)} viewportWidth={1440} />);
    expect(screen.queryByTestId("sessions-empty")).not.toBeInTheDocument();
    const openIds = screen.getAllByTestId(/^terminal-pane-/).map((el) => el.getAttribute("data-testid"));
    expect(openIds).toEqual(["terminal-pane-s3", "terminal-pane-s4", "terminal-pane-s5"]);
    expect(screen.getByTestId("terminal-pane-s3")).toHaveAttribute("data-focused", "true");
  });

  it("preserves focus on another pane when clicking CLOSE on an unfocused pane", () => {
    const onStopSession = vi.fn(() => Promise.resolve());
    render(
      <SessionsScreen
        sessions={SAMPLE_SESSIONS}
        viewportWidth={1440}
        onStopSession={onStopSession}
      />,
    );

    fireEvent.mouseDown(screen.getByTestId("terminal-pane-s3"));
    expect(screen.getByTestId("terminal-pane-s3")).toHaveAttribute("data-focused", "true");

    const closeS2 = screen.getByRole("button", { name: /Close Harbor/i });
    fireEvent.mouseDown(closeS2);
    fireEvent.click(closeS2);

    expect(onStopSession).toHaveBeenCalledTimes(1);
    expect(onStopSession).toHaveBeenCalledWith("s2");
    expect(screen.queryByTestId("terminal-pane-s2")).not.toBeInTheDocument();
    expect(screen.getByTestId("terminal-pane-s3")).toHaveAttribute("data-focused", "true");
  });
});
