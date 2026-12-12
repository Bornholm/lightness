import { parseMarkdown, type Block, type Inline } from "../lib/markdown";

function InlineNodes({ nodes }: { nodes: Inline[] }) {
  return (
    <>
      {nodes.map((node, i) => {
        switch (node.type) {
          case "text":
            return node.text;
          case "code":
            return <code key={i}>{node.text}</code>;
          case "strong":
            return (
              <strong key={i}>
                <InlineNodes nodes={node.children} />
              </strong>
            );
          case "em":
            return (
              <em key={i}>
                <InlineNodes nodes={node.children} />
              </em>
            );
          case "link":
            return (
              <a key={i} href={node.href} target="_blank" rel="noopener noreferrer">
                <InlineNodes nodes={node.children} />
              </a>
            );
        }
      })}
    </>
  );
}

function BlockNode({ block }: { block: Block }) {
  switch (block.type) {
    case "p":
      return (
        <p>
          <InlineNodes nodes={block.children} />
        </p>
      );
    case "h": {
      // Headings of a message sit below the headings of the page.
      const Tag = (`h${Math.min(6, block.level + 2)}`) as "h3";
      return (
        <Tag class="md-h">
          <InlineNodes nodes={block.children} />
        </Tag>
      );
    }
    case "code":
      return (
        <pre class="md-code">
          <code>{block.text}</code>
        </pre>
      );
    case "list": {
      const items = block.items.map((item, i) => (
        <li key={i}>
          <InlineNodes nodes={item} />
        </li>
      ));
      return block.ordered ? <ol>{items}</ol> : <ul>{items}</ul>;
    }
    case "quote":
      return (
        <blockquote>
          <InlineNodes nodes={block.children} />
        </blockquote>
      );
  }
}

/** Markdown as elements: text is never parsed as HTML. */
export function Markdown({ source }: { source: string }) {
  return (
    <div class="md">
      {parseMarkdown(source).map((block, i) => (
        <BlockNode key={i} block={block} />
      ))}
    </div>
  );
}
