import { describe, expect, it } from "vitest";
import { chatMarkdown } from "./chat-markup";

describe("chatMarkdown", () => {
  it("turns WhatsApp's one-asterisk bold into Markdown bold", () => {
    expect(chatMarkdown("oi *tudo bem* sim", "whatsapp")).toBe("oi **tudo bem** sim");
    expect(chatMarkdown("*a*", "whatsapp")).toBe("**a**");
    expect(chatMarkdown("(*ok*)!", "whatsapp")).toBe("(**ok**)!");
  });

  it("leaves what is not a WhatsApp bold span alone", () => {
    for (const s of [
      "* item\n* other",
      "2*3*4",
      "a * b * c",
      "**já negrito**",
      "*sem fim",
      "* a*",
      "*a *",
    ]) {
      expect(chatMarkdown(s, "whatsapp")).toBe(s);
    }
  });

  it("does not format inside code", () => {
    expect(chatMarkdown("```x *y* z``` e *w*", "whatsapp")).toBe("```x *y* z``` e **w**");
    expect(chatMarkdown("`*y*`", "whatsapp")).toBe("`*y*`");
  });

  it("keeps a bold span to one line", () => {
    expect(chatMarkdown("*a\nb*", "whatsapp")).toBe("*a\nb*");
  });

  it("leaves other platforms' text as it is", () => {
    expect(chatMarkdown("oi *tudo bem*", "discord")).toBe("oi *tudo bem*");
    expect(chatMarkdown("oi *tudo bem*")).toBe("oi *tudo bem*");
  });
});
