import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { ToolRow } from "./parts";

const LIST = `2 item(s), 1 waiting for a person:
- session s1 [needs_you: approval] Fix the login page · web · on it: bob (via mcp) · started 2h ago · wants to run bash npm test · /t/s1
- task t1 [running] Add rate limits · api · on it: alice · started just now · writing the middleware · https://7ar.test/#/tasks/t1`;

describe("work tool rows", () => {
  it("render the items of an answer as cards, not the raw text", () => {
    const { container } = render(<ToolRow toolName="list_work" argsText='{"query":"login"}' result={LIST} />);
    expect(screen.getByText("Looked at work")).toBeTruthy();
    expect(screen.getByText("“login”")).toBeTruthy();
    const cards = container.querySelectorAll('[data-kind="work-card"]');
    expect(cards.length).toBe(2);
    const first = cards[0]!;
    expect(first.textContent).toContain("Fix the login page");
    expect(first.textContent).toContain("needs you: approval");
    expect(first.textContent).toContain("bob");
    expect(first.textContent).toContain("started 2h ago");
    expect(first.textContent).toContain("wants to run bash npm test");
    expect(first.querySelector("a")?.getAttribute("href")).toBe("#/t/s1");
    expect(cards[1]!.querySelector("a")?.getAttribute("href")).toBe("https://7ar.test/#/tasks/t1");
    // The raw answer is folded away, a click from the row.
    expect(container.querySelector("pre")).toBeNull();
    fireEvent.click(screen.getByText("Looked at work"));
    expect(container.querySelector("pre")?.textContent).toBe(LIST);
  });

  it("show what was refused, and a failed call as an error", () => {
    render(<ToolRow toolName="act_on_work" argsText='{"action":"approve"}' result="NOT DONE: approve on session s1 must be taken in the web app (this command pushes to a branch). Send the person this link to do it there: /t/s1" />);
    expect(screen.getByText(/NOT DONE: approve on session s1/)).toBeTruthy();
    document.body.innerHTML = "";
    const { container } = render(<ToolRow toolName="get_work" argsText="{}" result="Not found: no such work item" isError />);
    expect(screen.getByText("Not found: no such work item")).toBeTruthy();
    expect(container.querySelector('[data-kind="work-card"]')).toBeNull();
  });
});
