import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { SafeMarkdown } from "./SafeMarkdown";

describe("SafeMarkdown (S-24)", () => {
  it("renders raw HTML and scripts as literal text without injecting DOM nodes", () => {
    const xss = `---\nid: x\n---\n\n# Note\n\n<script>alert(1)</script>\n\n<img src=x onerror=alert(2)>`;
    const { container } = render(<SafeMarkdown content={xss} />);
    expect(container.querySelector("script")).toBeNull();
    expect(container.querySelector("img")).toBeNull();
    expect(screen.getByText(/<script>alert\(1\)<\/script>/)).toBeInTheDocument();
    expect(screen.getByText(/<img src=x onerror=alert\(2\)>/)).toBeInTheDocument();
  });

  it("blocks javascript: and data: link schemes while allowing https links and wikilinks", () => {
    const onLink = vi.fn();
    render(
      <SafeMarkdown
        content={`[evil](javascript:alert(1)) [data](data:text/html,hi) [ok](https://example.com) [[ADR-001|See ADR]]`}
        onWikilinkClick={onLink}
      />,
    );
    expect(screen.queryByRole("link", { name: "evil" })).toBeNull();
    expect(screen.queryByRole("link", { name: "data" })).toBeNull();
    expect(screen.getByRole("link", { name: "ok" })).toHaveAttribute("href", "https://example.com");
    fireEvent.click(screen.getByRole("button", { name: "See ADR" }));
    expect(onLink).toHaveBeenCalledWith("ADR-001");
  });
});
