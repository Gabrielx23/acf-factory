---
id: lang-terminals
type: language
context: terminals
status: confirmed
approver: Gabriel
tags: [language, terminals]
links: ["[[c2-acf-factory]]", "[[sessions]]", "[[ui]]", "[[ADR-004-go-backend-sqlite]]", "[[ADR-012-react-ts-vite-ui]]"]
updated: 2026-12-21
---

# Terminals ubiquitous language

## Context boundaries
- **Owns:** Container TTY attachment, per-session WebSocket streaming, 10,000-line backend scrollback buffer, resize propagation, output throttling, and multi-window input arbitration.
- **Must never:** Mix two sessions in one stream, drop sessions when the browser closes, or accept unauthenticated/cross-origin WebSocket connections.

## Terminal stream

- **Definition:** A dedicated backend-owned TTY stream for a single session exposed over one authenticated localhost WebSocket to `xterm.js` (WebGL) in the Factory UI.
- **Rules and states:** Keeps 10,000 lines of scrollback per session on the backend so reload, a second browser window, or machine sleep restores full output. If the same session is open in two windows, both view output and only the last focused window sends input. Pane/window resize reaches the container TTY within one frame (container resized first, then redrawn). Targets under 30 ms keystroke-to-echo latency and throttles high-volume output per pane so noisy builds never freeze other panes. Focused terminal receives all keys (including `Ctrl+C`, `Ctrl+D`, `Esc`); factory shortcuts use a single prefix (`Cmd+K` macOS, `Ctrl+K` Linux). Bound strictly to `127.0.0.1` with per-install token, `Origin`, and `Host` validation (`S-13`).
- **Not to be confused with:** A host shell or a shared tmux server across clients.
- **Prohibited synonyms:** host PTY, shared console.
- **Related:** `[[sessions#Session|Session]]`, `[[ui#Waiting-on-you inbox|Waiting-on-you inbox]]`, `[[c2-acf-factory]]`, `[[ADR-012-react-ts-vite-ui]]`
- **Evidence:** `acf-project/kb/raw/processed/software-factory-plan.md`, `person: Gabriel`
- **Status:** confirmed
