import { Fragment } from 'react';
import ReactMarkdown, { defaultUrlTransform } from 'react-markdown';
import { bundledLanguages, type BundledLanguage } from 'shiki';
import { CodeBlock, CodeBlockCopyButton } from '@/components/ai-elements/code-block';

export function safePortalURL(value: string): string {
  const safe = defaultUrlTransform(value);
  if (!safe || /^(?:javascript|vbscript|data|file):/i.test(safe.replace(/[\u0000-\u0020]/g, ''))) return '';
  return /^(?:https?:|mailto:|\/|#|\.{1,2}\/)/i.test(safe) || !safe.includes(':') ? safe : '';
}
export function PortalMarkdown({ children }: { children: string }) {
  return (
    <div className='text-foreground/90 max-w-none space-y-4 text-sm leading-[1.75] break-words [&_a]:text-primary [&_a]:underline-offset-4 hover:[&_a]:underline [&_pre]:max-w-full [&_pre]:overflow-x-auto'>
      <ReactMarkdown
        skipHtml
        urlTransform={safePortalURL}
        disallowedElements={['img', 'iframe', 'script', 'style', 'object', 'embed', 'form', 'input']}
        components={{
          h1: ({ children }) => <h1 className='text-foreground mt-6 mb-3 text-xl leading-[1.3] font-semibold'>{children}</h1>,
          h2: ({ children }) => <h2 className='text-foreground mt-6 mb-2.5 text-lg leading-[1.35] font-semibold'>{children}</h2>,
          h3: ({ children }) => <h3 className='text-foreground mt-5 mb-2 text-base leading-[1.35] font-semibold'>{children}</h3>,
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
              <CodeBlock code={String(children).replace(/\n$/, '')} language={language} className='my-4 overflow-x-auto'>
                <CodeBlockCopyButton aria-label='Copy code' />
              </CodeBlock>
            );
          },
        }}
      >
        {children}
      </ReactMarkdown>
    </div>
  );
}
