/*
 * Text that people and chats write, made ready for the Markdown renderer (UI-09). It keeps their
 * line breaks: an Enter in a chat is a new line, where Markdown would join the lines (remarkBreaks).
 * WhatsApp marks bold with one asterisk, which Markdown reads as italic, so its *bold* becomes
 * **bold**; its _italic_, ~strike~ and ```code``` already read the same in Markdown with GFM.
 */

// A WhatsApp bold span: one asterisk at a word's edge, text that neither starts nor ends with a
// space, on one line, and one asterisk that ends a word. "* item" (a list) and "2*3*4" stay.
const WHATSAPP_BOLD = /(^|[^\p{L}\p{N}*\\])\*(?=\S)([^*\n]*?\S)\*(?=$|[^\p{L}\p{N}*])/gmu;
// Code spans and blocks, where nothing is formatting.
const CODE = /(```[\s\S]*?```|`[^`\n]+`)/;

/** The Markdown for a chat message's text on platform (a connector kind such as "whatsapp"). */
export function chatMarkdown(text: string, platform?: string): string {
  if (platform !== "whatsapp") return text;
  return text
    .split(CODE)
    .map((part, i) => (i % 2 === 1 ? part : part.replace(WHATSAPP_BOLD, "$1**$2**")))
    .join("");
}

interface Node {
  type: string;
  value?: string;
  children?: Node[];
}

/**
 * A remark plugin that turns every line break inside a paragraph into a hard break, as chats show
 * them (the same as remark-breaks, without the dependency).
 */
export function remarkBreaks() {
  return (tree: Node) => {
    split(tree);
  };
}

function split(node: Node) {
  if (!node.children) return;
  const out: Node[] = [];
  for (const child of node.children) {
    if (child.type === "text" && child.value?.includes("\n")) {
      child.value.split(/\r?\n|\r/).forEach((line, i) => {
        if (i > 0) out.push({ type: "break" });
        if (line) out.push({ type: "text", value: line });
      });
      continue;
    }
    split(child);
    out.push(child);
  }
  node.children = out;
}
