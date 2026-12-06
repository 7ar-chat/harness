import { fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { ChangesList } from "./panels";

describe("ChangesList", () => {
  it("opens a changed file's diff, and previews the file as it is now", () => {
    const onOpen = vi.fn();
    const onPreview = vi.fn();
    render(<ChangesList changes={{ added: 1, removed: 0, files: [{ path: "report.md", added: 1, removed: 0, edits: 1 }] }} onOpen={onOpen} onPreview={onPreview} />);
    const list = within(screen.getByRole("region", { name: "Changes" }));
    fireEvent.click(list.getByRole("button", { name: "Open the diff of report.md" }));
    expect(onOpen).toHaveBeenCalledWith("report.md");
    fireEvent.click(list.getByRole("button", { name: "Preview report.md" }));
    expect(onPreview).toHaveBeenCalledWith("report.md");
  });
});
