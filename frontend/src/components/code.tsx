import { InfoNote } from '@/components/info-note'
import { Label } from '@/components/ui/label'
import { memo, useMemo, type ReactNode } from 'react'
import { diffLines } from 'diff'
import { Textarea } from '@/components/ui/textarea'
import type { Format } from '@/lib/model'

// Render tokens as text nodes, never as HTML. Keep very long lines plain.
function syntax(line: string, format: Format): ReactNode {
  if (format === 'text' || line.length > 4096) return line
  if (/^\s*[#;!]/.test(line)) return <span className="comment">{line}</span>
  if (format === 'toml' && /^\s*\[/.test(line)) return <span className="key">{line}</span>
  const tokens = /"(?:[^"\\]|\\.)*"|'[^']*'|[\w.$-]+|#[^\n]*|[^\w.$'"#-]+|./gu
  const parts: ReactNode[] = []
  for (const match of line.matchAll(tokens)) {
    const token = match[0]
    const i = match.index!
    const kind = token.startsWith('#')
      ? 'comment'
      : /^\s*[:=]/.test(line.slice(i + token.length))
        ? 'key'
        : /^(true|false|null|yes|no)$/i.test(token)
          ? 'bool'
          : /^-?\d+(\.\d+)?$/.test(token)
            ? 'num'
            : !/^[\s:,=\[\]{}-]+$/.test(token)
              ? 'str'
              : ''
    parts.push(
      kind ? (
        <span key={i} className={kind}>
          {token}
        </span>
      ) : (
        token
      ),
    )
    if (parts.length > 300) return line
  }
  return parts
}

export const Code = memo(function Code({ text, format }: { text: string; format: Format }) {
  const lines = text.split('\n', 4001)
  const highlight = text.length < 160000
  return (
    <>
      <div className="code" tabIndex={0} aria-label="配置内容">
        <pre>
          {lines.slice(0, 4000).map((line, index) => (
            <span className="line" key={index}>
              <span className="ln" aria-hidden="true">
                {index + 1}
              </span>
              {highlight ? syntax(line, format) : line}
              {'\n'}
            </span>
          ))}
        </pre>
      </div>
      {lines.length > 4000 && <p className="help">仅显示前 4000 行，复制可获得完整内容。</p>}
    </>
  )
})

type DiffProps = { before: string; after: string; from?: string; to?: string }
export const Diff = memo(function Diff({ before, after, from = '当前版本', to = '变更后' }: DiffProps) {
  const changes = useMemo(() => {
    if (before.split('\n', 4001).length > 4000 || after.split('\n', 4001).length > 4000) return
    return diffLines(before, after, { timeout: 90, maxEditLength: 1500 })
  }, [before, after])
  if (before === after) return <InfoNote>两个版本的正文相同，请核对格式和变更说明。</InfoNote>
  if (!changes)
    return (
      <div className="space-y-3">
        <InfoNote>差异较大，请分别核对以下两份完整正文。</InfoNote>
        <Label className="field">
          {from}
          <Textarea className="raw" readOnly value={before} />
        </Label>
        <Label className="field">
          {to}
          <Textarea className="raw" readOnly value={after} />
        </Label>
      </div>
    )
  let oldLine = 0,
    newLine = 0
  return (
    <div>
      <div className="diff-legend">
        <span className="minus">− {from}</span>
        <span className="add">+ {to}</span>
      </div>
      <div className="code diff" tabIndex={0} aria-label="逐行变更">
        <pre>
          {changes.map((change, block) => {
            const lines = change.value.split('\n')
            const ended = change.value.endsWith('\n')
            if (ended) lines.pop()
            const kind = change.added ? 'add' : change.removed ? 'minus' : ''
            return lines.map((line, i) => (
              <span className={`line ${kind}`} key={`${block}:${i}`}>
                <span className="ln" aria-hidden="true">
                  {!change.added && ++oldLine}
                </span>
                <span className="ln" aria-hidden="true">
                  {!change.removed && ++newLine}
                </span>
                <span className="sign">{change.added ? '+' : change.removed ? '−' : ' '}</span>
                {line}
                {kind && line.endsWith('\r') && <small> CRLF</small>}
                {kind && !ended && i === lines.length - 1 && <small> 末尾无换行</small>}
                {'\n'}
              </span>
            ))
          })}
        </pre>
      </div>
    </div>
  )
})
