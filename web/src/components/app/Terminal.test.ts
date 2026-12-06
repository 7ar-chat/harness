import { describe, expect, it } from "vitest";
import { inertStyleDocument, withInertStyles } from "./Terminal";

describe("xterm's styles under the CSP", () => {
  it("gives xterm a document whose <style> is an inert, hidden holder", () => {
    const doc = inertStyleDocument();
    expect(doc instanceof Document).toBe(true); // xterm only honours documentOverride when it is a Document
    const s = doc.createElement("style");
    expect(s.tagName).toBe("DIV");
    expect(s.hidden).toBe(true);
    expect(s.hasAttribute("data-xterm-style")).toBe(true);
    expect(doc.createElement("span").tagName).toBe("SPAN");
    expect(typeof doc.createDocumentFragment().appendChild).toBe("function"); // other methods still work (bound to the real document)
  });

  it("makes the page document's createElement inert only while the callback runs", () => {
    const inside = withInertStyles(() => document.createElement("style"));
    expect(inside.tagName).toBe("DIV");
    expect(Object.prototype.hasOwnProperty.call(document, "createElement")).toBe(false);
    expect(document.createElement("style").tagName).toBe("STYLE");
  });
});
