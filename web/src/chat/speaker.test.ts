import { describe, expect, it } from "vitest";
import type { Author } from "@/api/types";
import { speakerOf } from "./ChatView";

const people: Record<string, Author> = { carol: { login: "carol", name: "Carol Diaz" }, bob: { login: "bob", name: "Bob Roe" } };
const users = (l: string) => people[l];
const me: Author = { login: "carol", name: "Carol Diaz" };

describe("speakerOf", () => {
  it("names your own messages You, and other people by their name", () => {
    expect(speakerOf({ login: "carol" }, me, users)).toMatchObject({ kind: "human", name: "You", self: true });
    expect(speakerOf(undefined, me, users)).toMatchObject({ kind: "human", name: "You", self: true });
    expect(speakerOf({ login: "bob" }, me, users)).toMatchObject({ kind: "human", name: "Bob Roe", self: false });
  });

  it("names an assistant once, by whose it is, without repeating the role", () => {
    expect(speakerOf({ login: "", kind: "supervisor", onBehalfOf: "carol" }, me, users)).toMatchObject({ kind: "assistant", name: "Your assistant" });
    expect(speakerOf({ login: "", kind: "supervisor", onBehalfOf: "carol" }, { login: "bob" }, users)).toMatchObject({ kind: "assistant", name: "Carol Diaz's assistant", self: false });
    expect(speakerOf({ login: "dave", kind: "supervisor" }, me, users).name).toBe("dave's assistant");
    expect(speakerOf({ login: "", kind: "supervisor" }, me, users).name).toBe("Assistant");
  });

  it("names the watcher", () => {
    expect(speakerOf({ login: "", kind: "system" }, me, users)).toMatchObject({ kind: "watcher", name: "Watcher" });
  });
});
