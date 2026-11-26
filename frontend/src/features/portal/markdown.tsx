import { Fragment } from 'react';
import ReactMarkdown, { defaultUrlTransform } from 'react-markdown';
import { bundledLanguages, type BundledLanguage } from 'shiki';
import { CodeBlock, CodeBlockCopyButton } from '@/components/ai-elements/code-block';

const DISALLOWED_HTML_ELEMENTS = ['img', 'iframe', 'script', 'style', 'object', 'embed', 'form', 'input'];
const TABLE_SEPARATOR_RE = /^\s*\|?(?:\s*:?-{3,}:?\s*\|)+\s*:?-{3,}:?\s*\|?\s*$/;

export function safePortalURL(value: string): string {
  const safe = defaultUrlTransform(value);
  if (!safe || /^(?:javascript|vbscript|data|file):/i.test(safe.replace(/[\u0000-\u0020]/g, ''))) return '';
  return /^(?:https?:|mailto:|\/|#|\.{1,2}\/)/i.test(safe) || !safe.includes(':') ? safe : '';
}

type MarkdownSegment =
  | { kind: 'markdown'; content: string }
  | { kind: 'table'; headers: string[]; rows: string[][] };

function splitTableCells(line: string): string[] {
  const trimmed = line.trim().replace(/^\|/, '').replace(/\|$/, '');
  const cells: string[] = [];
  let cur = '';
  let inTicks = false;
  for (let i = 0; i < trimmed.length; i += 1) {
    const ch = trimmed[i];
    if (ch === '`') {
      inTicks = !inTicks;
      cur += ch;
    } else if (ch === '\\' && i + 1 < trimmed.length && trimmed[i + 1] === '|') {
      cur += '|';
      i += 1;
    } else if (ch === '|' && !inTicks) {
      cells.push(cur.trim());
      cur = '';
    } else {
      cur += ch;
    }
  }
  cells.push(cur.trim());
  return cells;
}

function splitMarkdownTables(raw: string): MarkdownSegment[] {
  const lines = raw.split(/\r?\n/);
  const segments: MarkdownSegment[] = [];
  let mdBuffer: string[] = [];
  let inFence: string | null = null;

  const flushMd = () => {
    if (mdBuffer.length > 0) {
      const text = mdBuffer.join('\n');
      if (text.trim()) segments.push({ kind: 'markdown', content: text });
      mdBuffer = [];
    }
  };

  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    const fenceMatch = /^\s*(`{3,}|~{3,})/.exec(line);
    if (fenceMatch) {
      const marker = fenceMatch[1][0];
      if (!inFence) inFence = marker;
      else if (inFence === marker) inFence = null;
      mdBuffer.push(line);
      i += 1;
      continue;
    }

    if (
      !inFence &&
      i + 1 < lines.length &&
      line.includes('|') &&
      TABLE_SEPARATOR_RE.test(lines[i + 1])
    ) {
      const headers = splitTableCells(line);
      const sepCols = splitTableCells(lines[i + 1]);
      if (headers.length >= 2 && headers.length === sepCols.length) {
        flushMd();
        i += 2;
        const rows: string[][] = [];
        while (i < lines.length && lines[i].trim() !== '' && lines[i].includes('|') && !/^\s*(`{3,}|~{3,})/.test(lines[i])) {
          rows.push(splitTableCells(lines[i]));
          i += 1;
        }
        segments.push({ kind: 'table', headers, rows });
        continue;
      }
    }

    mdBuffer.push(line);
    i += 1;
  }

  flushMd();
  return segments;
}

function InlinePortalMarkdown({ children }: { children: string }) {
  return (
    <ReactMarkdown
      skipHtml
      urlTransform={safePortalURL}
      disallowedElements={DISALLOWED_HTML_ELEMENTS}
      components={{
        p: ({ children }) => <>{children}</>,
        a: ({ href, children }) => (
          <a href={href} target='_blank' rel='noopener noreferrer'>
            {children}
          </a>
        ),
        code: ({ children }) => (
          <code className='bg-secondary/80 text-foreground rounded px-1.5 py-0.5 font-mono text-[12.5px]'>{children}</code>
        ),
      }}
    >
      {children}
    </ReactMarkdown>
  );
}

function PortalMarkdownBlock({ content }: { content: string }) {
  return (
    <ReactMarkdown
      skipHtml
      urlTransform={safePortalURL}
      disallowedElements={DISALLOWED_HTML_ELEMENTS}
      components={{
        h1: ({ children }) => <h1 className='text-foreground mt-6 mb-3 text-xl leading-[1.3] font-semibold'>{children}</h1>,
        h2: ({ children }) => <h2 className='text-foreground mt-6 mb-2.5 text-lg leading-[1.35] font-semibold'>{children}</h2>,
        h3: ({ children }) => <h3 className='text-foreground mt-5 mb-2 text-base leading-[1.35] font-semibold'>{children}</h3>,
        hr: () => <hr className='border-border/70 my-6' />,
        p: ({ children }) => <p className='leading-[1.75]'>{children}</p>,
        ul: ({ children }) => <ul className='list-disc space-y-2 pl-5'>{children}</ul>,
        ol: ({ children }) => <ol className='list-decimal space-y-2.5 pl-5'>{children}</ol>,
        li: ({ children }) => <li className='leading-[1.7]'>{children}</li>,
        blockquote: ({ children }) => (
          <blockquote className='bg-secondary/65 text-muted-foreground rounded-lg px-4 py-3 text-sm leading-relaxed'>
            {children}
          </blockquote>
        ),
        a: ({ href, children }) => (
          <a href={href} target='_blank' rel='noopener noreferrer'>
            {children}
          </a>
        ),
        pre: ({ children }) => <Fragment>{children}</Fragment>,
        code: ({ className, children }) => {
          const name = /language-([^\s]+)/.exec(className || '')?.[1];
          if (!name) return <code className='bg-secondary/80 text-foreground rounded px-1.5 py-0.5 font-mono text-[13px]'>{children}</code>;
          const language: BundledLanguage = Object.prototype.hasOwnProperty.call(bundledLanguages, name)
            ? (name as BundledLanguage)
            : ('text' as BundledLanguage);
          return (
            <CodeBlock
              code={String(children).replace(/\n$/, '')}
              language={language}
              className='my-4 overflow-x-auto [&_code]:break-words [&_pre]:pr-12 [&_pre]:whitespace-pre-wrap'
            >
              <CodeBlockCopyButton aria-label='Copy code' className='bg-background/90 backdrop-blur-xs' />
            </CodeBlock>
          );
        },
      }}
    >
      {content}
    </ReactMarkdown>
  );
}

export function PortalMarkdown({ children }: { children: string }) {
  const segments = splitMarkdownTables(children);
  return (
    <div className='text-foreground/90 max-w-none space-y-4 text-sm leading-[1.75] break-words [&_a]:text-primary [&_a]:underline-offset-4 hover:[&_a]:underline [&_pre]:max-w-full [&_pre]:overflow-x-auto'>
      {segments.length <= 1 && segments[0]?.kind !== 'table' ? (
        <PortalMarkdownBlock content={children} />
      ) : (
        segments.map((seg, idx) =>
          seg.kind === 'markdown' ? (
            <PortalMarkdownBlock key={idx} content={seg.content} />
          ) : (
            <div key={idx} className='border-border/75 my-4 overflow-x-auto rounded-lg border'>
              <table className='w-full border-collapse text-left text-xs sm:text-sm'>
                <thead className='border-border/75 bg-secondary/65 border-b'>
                  <tr>
                    {seg.headers.map((header, hi) => (
                      <th key={hi} className='text-foreground px-3.5 py-2.5 font-semibold'>
                        <InlinePortalMarkdown>{header}</InlinePortalMarkdown>
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody className='divide-border/55 divide-y'>
                  {seg.rows.map((row, ri) => (
                    <tr key={ri} className='bg-card/45'>
                      {seg.headers.map((_, ci) => (
                        <td key={ci} className='px-3.5 py-2.5 align-top leading-relaxed'>
                          <InlinePortalMarkdown>{row[ci] ?? ''}</InlinePortalMarkdown>
                        </td>
                      ))}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )
        )
      )}
    </div>
  );
}
