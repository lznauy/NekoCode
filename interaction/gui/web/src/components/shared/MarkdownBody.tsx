import ReactMarkdown from 'react-markdown'
import type { Components } from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { CodeBlock } from './CodeBlock'
import { memo } from 'react'

interface MarkdownBodyProps {
  text: string
}

// 组件映射保持稳定: 提升到模块作用域, 避免每次渲染重建对象导致内部元素 memo 失效。
const markdownComponents: Components = {
  img({ src, alt }) {
    const text = src ? (alt ? `${alt}: ${src}` : src) : alt || ''
    return (
      <code className="rounded bg-surface-3/70 px-[5px] py-px font-mono text-[0.85em] text-warning [overflow-wrap:anywhere]">
        {text}
      </code>
    )
  },
  pre({ node, children }) {
    const code = node?.children[0]
    if (code?.type !== 'element' || code.tagName !== 'code') return <pre>{children}</pre>
    const text = code.children[0]
    const classes = code.properties.className
    const language = Array.isArray(classes) ? classes.find(c => typeof c === 'string' && c.startsWith('language-')) : undefined
    return <CodeBlock lang={typeof language === 'string' ? language.slice(9) : 'text'} code={text?.type === 'text' ? text.value.replace(/\n$/, '') : ''} />
  },
  code({ children }) {
    return (
      <code className="rounded bg-surface-3/70 px-[5px] py-px font-mono text-[0.85em] text-warning">
        {children}
      </code>
    )
  },
}

const remarkPlugins = [remarkGfm]

export const MarkdownBody = memo(function MarkdownBody({ text }: MarkdownBodyProps) {
  return (
    <div className="markdown">
      <ReactMarkdown remarkPlugins={remarkPlugins} components={markdownComponents}>
        {text}
      </ReactMarkdown>
    </div>
  )
})
