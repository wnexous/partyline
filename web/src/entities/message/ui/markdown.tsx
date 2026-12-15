import { ImageIcon } from "lucide-react";
import ReactMarkdown, { type Components } from "react-markdown";
import remarkGfm from "remark-gfm";
import { remarkBreaks } from "../lib/chat-markup";

/*
 * Message text as Markdown (UI-09). Raw HTML is never rendered: react-markdown turns it into
 * plain text (no rehype-raw), and its default URL transform drops javascript: and other unsafe
 * protocols. Images are shown as links so remote content never loads on its own.
 */

const components: Components = {
  a: ({ node: _node, href, children, ...props }) => (
    <a {...props} href={href} target="_blank" rel="noopener noreferrer nofollow">
      {children}
    </a>
  ),
  img: ({ src, alt }) => {
    const url = typeof src === "string" ? src : "";
    return (
      <a
        href={url}
        target="_blank"
        rel="noopener noreferrer nofollow"
        className="inline-flex items-center gap-1"
      >
        <ImageIcon className="size-3.5" aria-hidden="true" />
        {alt || url}
      </a>
    );
  },
};

/** The host a link goes to, or "" when its URL has none. */
function hostOf(href: string | undefined): string {
  try {
    return href ? new URL(href).host : "";
  } catch {
    return "";
  }
}

/*
 * A chat's text is written by anyone: a link whose words hide where it goes ("[your bank](...)")
 * shows its host after them.
 */
const chatComponents: Components = {
  ...components,
  a: ({ node: _node, href, children, ...props }) => {
    const host = hostOf(href);
    const words = typeof children === "string" ? children : "";
    const plain = words !== "" && (words === href || href === `mailto:${words}`);
    return (
      <a {...props} href={href} target="_blank" rel="noopener noreferrer nofollow">
        {children}
        {host && !plain ? <span className="text-muted-foreground"> ({host})</span> : null}
      </a>
    );
  },
};

const agentPlugins = [remarkGfm];
const chatPlugins = [remarkGfm, remarkBreaks];

export interface MarkdownProps {
  text: string;
  /**
   * agent: Markdown as AIs write it. person: what a person typed, its line breaks kept.
   * chat: the same for a chat's text, and links show where they go.
   */
  variant?: "agent" | "person" | "chat";
}

export default function Markdown({ text, variant = "agent" }: MarkdownProps) {
  return (
    <div className="message-markdown">
      <ReactMarkdown
        remarkPlugins={variant === "agent" ? agentPlugins : chatPlugins}
        components={variant === "chat" ? chatComponents : components}
      >
        {text}
      </ReactMarkdown>
    </div>
  );
}
