import { Input } from '@/components/ui/input'
import { Field, FieldLabel } from '@/components/ui/field'
import { ValidatedInput } from '@/components/validated-input'
import { InfoNote } from '@/components/info-note'
import { Label } from '@/components/ui/label'
import { useCallback, useRef, useState } from 'react'
import { FileDiff, PencilLine } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Choice } from '@/components/choice'
import { Textarea } from '@/components/ui/textarea'
import { Failure, Loading, Modal, Note, type Fields } from '@/components/shared'
import { Diff } from '@/components/code'
import { useChanges, useConsole, useRecord } from '@/console'
import { ApiError } from '@/lib/api'
import {
  date,
  formats,
  idHelp,
  keyOf,
  path,
  revision,
  roles,
  sizeOf,
  validID,
  type Approver,
  type Current,
  type Format,
  type Gray,
  type Meta,
  type Snapshot,
} from '@/lib/model'

function ApprovalFields({ namespace, changes }: { namespace: string; changes: ReturnType<typeof useChanges> }) {
  const approvers = useRecord<Approver[]>(`/v1/approvers?namespace=${encodeURIComponent(namespace)}`)
  const { assignee, setAssignee, required, review } = changes
  const direct = !required(namespace)
  const options: [string, string][] = [['', direct ? '不指定，直接执行' : '不指定，由其他管理员审批']]
  for (const approver of approvers.data ?? [])
    options.push([approver.name, `${approver.name} / ${roles[approver.role]}`])
  // Never silently switch a selected approval back to a direct publish after a refetch.
  const stale = !!assignee && !options.some(([name]) => name === assignee)
  if (stale) options.push([assignee, `${assignee}（已不可用）`])
  return (
    <div className="space-y-2">
      <div className="field-row">
        <Field className="field">
          <FieldLabel htmlFor="assignee">指定审批人（可选）</FieldLabel>
          <Choice
            id="assignee"
            value={assignee}
            onChange={setAssignee}
            disabled={!assignee && options.length === 1}
            options={options}
            aria-describedby="assigneeHelp"
          />
        </Field>
        <Note required={review(namespace)} />
      </div>
      <p id="assigneeHelp" className="help" aria-live="polite">
        {stale
          ? '该审批人已不可用，请重新选择。'
          : approvers.isPending
            ? '正在加载审批人…'
            : !approvers.data?.length
              ? '暂无可指定的审批人。仅列出已完成改密、在此空间有审批权的其他账号。'
              : assignee
                ? `仅 ${assignee} 可处理此申请。若已绑定通知渠道，系统将发送提醒。`
                : direct
                  ? '指定审批人后，变更将在对方批准后生效。'
                  : '指定审批人后，只有该账号能处理申请。'}
      </p>
      {approvers.error && <Failure error={approvers.error} retry={approvers.refetch} />}
    </div>
  )
}

type EditorProps = { meta?: Meta; clone?: boolean; gray?: Gray | null }
export function Editor({ meta, clone, gray }: EditorProps) {
  const source = useRecord<Snapshot>(meta ? revision(meta, meta.version) : undefined)
  const title = gray !== undefined ? '灰度发布' : clone ? '克隆配置' : meta ? '编辑配置' : '新建配置'
  if (meta && !source.data)
    return (
      <Modal sheet title={title} description={keyOf(meta)}>
        {source.error ? <Failure error={source.error} retry={source.refetch} /> : <Loading />}
      </Modal>
    )
  if (clone && source.data?.sensitive)
    return (
      <Modal title={title} description={keyOf(source.data)}>
        <InfoNote>敏感配置不能克隆。</InfoNote>
      </Modal>
    )
  return <Draft title={title} snapshot={source.data} clone={clone} gray={gray} />
}

function Draft({
  title,
  snapshot,
  clone,
  gray,
}: Omit<EditorProps, 'meta'> & { title: string; snapshot?: Snapshot }) {
  const { api, space, catalog, done } = useConsole()
  const changes = useChanges()
  const { review, submit } = changes
  const [target, setTarget] = useState(space!.id)
  const destination = catalog.spaces.find((n) => n.id === target)
  const [base, setBase] = useState(clone ? undefined : snapshot)
  const source = gray?.candidate ?? snapshot
  const [format, setFormat] = useState<Format>(source?.format ?? 'yaml')
  const [text, setText] = useState(source?.content ?? '')
  const [preview, setPreview] = useState(false)
  const [conflict, setConflict] = useState(false)
  const [rebased, setRebased] = useState(false)
  const area = useRef<HTMLTextAreaElement>(null)
  const bindEditor = useCallback((el: HTMLTextAreaElement | null) => {
    area.current = el
    if (!el) return
    // Chromium can re-layout the textarea once per newline on bulk insertion.
    // Replace only the selected range once, leaving normal typing and IME native.
    type Edit = { value: string; start: number; end: number }
    let undo: Edit | undefined, redo: Edit | undefined, expected: string | undefined
    const save = () => ({ value: el.value, start: el.selectionStart, end: el.selectionEnd })
    const bulk = (event: Event, data?: string | null) => {
      if (!event.cancelable || !data || data.length < 256 || data.split('\n', 257).length < 257) return
      event.preventDefault()
      undo = save()
      redo = undefined
      el.setRangeText(data.replace(/\r\n?/g, '\n'), undo.start, undo.end, 'end')
      expected = el.value
      setText(el.value)
    }
    const before = (event: InputEvent) => {
      if (!event.isComposing && ['insertText', 'insertFromPaste'].includes(event.inputType))
        bulk(event, event.data)
    }
    const paste = (event: ClipboardEvent) => bulk(event, event.clipboardData?.getData('text/plain'))
    const key = (event: KeyboardEvent) => {
      if (event.isComposing || event.altKey || !(event.ctrlKey || event.metaKey)) return
      const k = event.key.toLowerCase()
      if (k !== 'z' && k !== 'y') return
      const forward = k === 'y' || event.shiftKey
      const edit = forward ? redo : undo
      if (!edit || el.value !== expected) return
      event.preventDefault()
      if (forward) {
        undo = save()
        redo = undefined
      } else {
        redo = save()
        undo = undefined
      }
      expected = el.value = edit.value
      el.setSelectionRange(edit.start, edit.end)
      setText(el.value)
    }
    el.addEventListener('beforeinput', before)
    el.addEventListener('paste', paste)
    el.addEventListener('keydown', key)
    return () => {
      el.removeEventListener('beforeinput', before)
      el.removeEventListener('paste', paste)
      el.removeEventListener('keydown', key)
      area.current = null
    }
  }, [])
  const isGray = gray !== undefined
  const approval = review(target)
  const original = source?.content ?? ''
  // A textarea exposes LF even for CRLF input. Preserve the source convention on save.
  const content =
    original.includes('\r\n') && !/(^|[^\r])\n/.test(original) ? text.replace(/\r?\n/g, '\r\n') : text
  const size = sizeOf(content)
  function detect(name: string) {
    const ext = name.split('.').at(-1)?.toLowerCase()
    const match = formats.find((fmt) => fmt === ext)
    if (match) setFormat(match)
    else if (ext === 'yml') setFormat('yaml')
    else if (ext === 'txt') setFormat('text')
  }
  async function publish(fields: Fields) {
    const key = base || { namespace: target, group: fields.group.trim(), dataId: fields.id.trim() }
    if (!destination) throw new Error('目标空间已不可用。')
    if (![key.dataId, key.group, key.namespace].every((value) => validID.test(value)))
      throw new Error(`请检查 Data ID 和分组。${idHelp}`)
    if (clone && snapshot && keyOf(key) === keyOf(snapshot))
      throw new Error('克隆时请更换空间、分组或 Data ID。')
    if (source?.sensitive && !content) throw new Error('请填写完整的新内容，敏感配置不自动填充原文。')
    if (size > 1048576) throw new Error('单条配置不能超过 1 MiB。')
    const change = { content, format, note: fields.note.trim(), expectedVersion: base?.version ?? 0 }
    if (isGray && base) {
      const percent = Number(fields.percent)
      const instances = Array.from(new Set(fields.instances.split(/[,，\s]+/).filter(Boolean)))
      if (!Number.isInteger(percent) || percent < 0 || percent > 100 || !fields.percent.trim())
        throw new Error('请输入 0 至 100 的整数。')
      if (!percent && !instances.length) throw new Error('请输入分桶比例或指定实例 ID。')
      if (!change.note) throw new Error('请填写灰度发布说明。')
      await api.json(`${path(base)}/gray`, 'PUT', {
        ...change,
        expectedGray: gray?.revision ?? 0,
        percent,
        instances,
      })
      done('灰度已生效', base, 'gray')
      return
    }
    try {
      await submit(key, 'publish', change)
    } catch (err) {
      if (err instanceof ApiError && err.status === 409 && err.message.includes('版本冲突')) {
        if (!base) throw new Error('此配置已存在或尚在回收站，请更换标识或恢复原配置。')
        setRebased(false)
        setConflict(true)
        setPreview(false)
        throw new Error('版本冲突。已保留你的草稿，请对比服务器版本后继续。')
      }
      throw err
    }
  }
  return (
    <Modal
      title={title}
      sheet
      description={
        <span id="baseInfo">
          {destination?.name} / {target}　{base && `基于 v${base.version}　`}
          {isGray ? '仅对命中规则的实例生效' : approval ? '审批通过后生效' : '发布后立即生效'}
        </span>
      }
      submit={isGray ? '发布灰度' : approval ? '提交审批' : '发布配置'}
      onSubmit={publish}
      disabled={conflict || !destination}
      resetErrorKey={base?.version}
    >
      {clone && (
        <Field className="field">
          <FieldLabel htmlFor="cloneTarget">目标命名空间</FieldLabel>
          <Choice
            id="cloneTarget"
            value={target}
            onChange={(id) => {
              if (id !== target) changes.setAssignee('')
              setTarget(id)
            }}
            options={catalog.spaces.map((n) => [n.id, `${n.name} / ${n.id}`])}
          />
        </Field>
      )}
      {isGray ? (
        <>
          <strong>{keyOf(base!)}</strong>
          <div className="field-row">
            <Field className="field">
              <FieldLabel htmlFor="grayPercent">分桶比例（%）</FieldLabel>
              <ValidatedInput
                id="grayPercent"
                name="percent"
                inputMode="numeric"
                pattern="(?:100|[1-9]?[0-9])"
                issue="请输入 0 至 100 的整数。"
                required
                defaultValue={gray?.percent ?? 0}
              />
            </Field>
            <Field className="field">
              <FieldLabel htmlFor="grayInstances">指定实例 ID</FieldLabel>
              <Input
                id="grayInstances"
                name="instances"
                placeholder="多个 ID 以逗号分隔"
                defaultValue={gray?.instances?.join(',') ?? ''}
              />
            </Field>
          </div>
          <p className="help">指定实例或分桶任一命中即读取灰度内容。未传实例 ID 的请求只读取正式版本。</p>
        </>
      ) : (
        <div className="field-row config-fields">
          <Field className="field">
            <FieldLabel htmlFor="dataId">Data ID</FieldLabel>
            <ValidatedInput
              issue="请填写有效的 Data ID。"
              pattern={validID.source}
              id="dataId"
              name="id"
              required
              maxLength={128}
              placeholder="service.yaml"
              title={idHelp}
              disabled={!!base}
              data-initial-focus={!base || undefined}
              defaultValue={snapshot?.dataId}
              onChange={(event) => detect(event.target.value)}
            />
          </Field>
          <Field className="field">
            <FieldLabel htmlFor="configGroup">分组</FieldLabel>
            <ValidatedInput
              issue="请填写有效的分组。"
              pattern={validID.source}
              id="configGroup"
              name="group"
              maxLength={128}
              required
              title={idHelp}
              disabled={!!base}
              defaultValue={snapshot?.group ?? 'DEFAULT_GROUP'}
            />
          </Field>
          <Field className="field">
            <FieldLabel htmlFor="format">格式</FieldLabel>
            <Choice
              id="format"
              value={format}
              onChange={(value) => setFormat(value as Format)}
              options={formats.map((fmt) => [fmt, fmt.toUpperCase()])}
            />
          </Field>
        </div>
      )}
      {source?.sensitive && <InfoNote>敏感配置不会填充旧正文。请输入完整新内容，发布后将替换原文。</InfoNote>}
      <div className="draft">
        <div className="lineup mb-2">
          <Label className="font-medium" htmlFor="content">
            {isGray ? `灰度内容（${format.toUpperCase()}）` : '配置内容'}
          </Label>
          <Button
            variant="outline"
            size="sm"
            type="button"
            id="toggleDiff"
            disabled={!!source?.sensitive}
            aria-pressed={preview}
            onClick={() => setPreview(!preview)}
          >
            {preview ? (
              <>
                <PencilLine />
                继续编辑
              </>
            ) : (
              <>
                <FileDiff />
                预览变更
              </>
            )}
          </Button>
        </div>
        {preview ? (
          <div id="draftDiff">
            <Diff
              before={base?.content ?? ''}
              after={content}
              from={base ? `正式版本 v${base.version} (${base.format})` : '新建前'}
              to={`草稿 (${format})`}
            />
          </div>
        ) : (
          <Textarea
            ref={bindEditor}
            className="raw"
            id="content"
            data-initial-focus={!!base || undefined}
            name="content"
            spellCheck={false}
            autoCapitalize="none"
            wrap="off"
            value={text}
            onChange={(event) => setText(event.target.value)}
            placeholder="输入配置内容"
            aria-describedby="draftSize"
            aria-keyshortcuts="Control+] Meta+]"
            onKeyDown={(event) => {
              if (!event.nativeEvent.isComposing && event.key === ']' && (event.ctrlKey || event.metaKey)) {
                event.preventDefault()
                const input = event.currentTarget
                input.setRangeText('  ', input.selectionStart, input.selectionEnd, 'end')
                setText(input.value)
              }
            }}
          />
        )}
        <div id="draftSize" className="mt-2 text-right text-xs text-muted-foreground">
          <span className="mr-4 hidden sm:inline">Ctrl / ⌘ + ] 插入两个空格</span>
          {size.toLocaleString()} B / 1 MiB
        </div>
      </div>
      {conflict && base && (
        <Conflict
          base={base}
          text={content}
          accept={(latest) => {
            setBase(latest)
            setConflict(false)
            setPreview(false)
            setRebased(true)
            requestAnimationFrame(() => area.current?.focus())
          }}
        />
      )}
      {rebased && (
        <InfoNote role="status">基准已切换至 v{base?.version}，原草稿仍保留。请手动合并后再次提交。</InfoNote>
      )}
      {isGray ? <Note required /> : <ApprovalFields namespace={target} changes={changes} />}
    </Modal>
  )
}

function Conflict({ base, text, accept }: { base: Meta; text: string; accept: (latest: Snapshot) => void }) {
  const [inspect, setInspect] = useState(false)
  const status = useRecord<Current>(inspect ? `${path(base)}/gray` : undefined)
  const current = status.data?.current
  const latest = useRecord<Snapshot>(current && !current.deleted ? revision(base, current.version) : undefined)
  if (!inspect)
    return (
      <Button type="button" variant="outline" id="inspectConflict" onClick={() => setInspect(true)}>
        对比服务器版本并保留草稿
      </Button>
    )
  if (status.error || latest.error)
    return (
      <Failure
        error={(status.error || latest.error)!}
        retry={status.error ? status.refetch : latest.refetch}
      />
    )
  if (status.data && (!current || current.deleted))
    return <InfoNote>配置已删除。请复制草稿，恢复配置后再编辑。</InfoNote>
  if (latest.data?.sensitive) return <InfoNote>此键为敏感配置，请关闭编辑器并重新查看当前版本。</InfoNote>
  const snapshot = latest.data
  return snapshot ? (
    <div className="space-y-3">
      <Diff
        before={snapshot.content}
        after={text}
        from={`服务器 v${snapshot.version} (${snapshot.format})`}
        to="你的草稿"
      />
      <Button type="button" id="acceptBase" variant="outline" onClick={() => accept(snapshot)}>
        基于 v{snapshot.version} 继续编辑
      </Button>
    </div>
  ) : (
    <Loading />
  )
}

export function Compare({ meta, target }: { meta: Meta; target: number }) {
  const { canEdit } = useConsole()
  const changes = useChanges()
  const { review, submit } = changes
  const now = useRecord<Snapshot>(revision(meta, meta.version))
  const old = useRecord<Snapshot>(revision(meta, target))
  const action = meta.deleted ? '恢复' : '回滚'
  const approval = review(meta.namespace)
  return (
    <Modal
      title={canEdit ? `${action}配置` : '版本对比'}
      description={keyOf(meta)}
      wide
      disabled={!now.data || !old.data}
      submit={canEdit ? (approval ? '提交审批' : `确认${action}`) : undefined}
      onSubmit={
        canEdit
          ? async (fields) =>
              submit(meta, 'rollback', {
                expectedVersion: meta.version,
                targetVersion: target,
                note: fields.note.trim() || (approval ? '' : `${action}至 v${target}`),
              })
          : undefined
      }
    >
      {now.error || old.error ? (
        <Failure error={(now.error || old.error)!} retry={now.error ? now.refetch : old.refetch} />
      ) : !now.data || !old.data ? (
        <Loading />
      ) : (
        <>
          <p>
            {old.data.note || '无历史发布说明'}　
            <span className="help">
              {old.data.author}　{date(old.data.updated)}
            </span>
          </p>
          {now.data.sensitive || old.data.sensitive ? (
            <InfoNote>敏感配置不显示差异。请在历史版本中验证后查看正文，再决定是否回滚。</InfoNote>
          ) : (
            <Diff
              before={now.data.content}
              after={old.data.content}
              from={`当前 v${meta.version} (${meta.format})`}
              to={`目标 v${target} (${old.data.format})`}
            />
          )}
          {canEdit && (
            <>
              <InfoNote>
                {approval ? '审批通过' : '确认'}后，将 v{target} 的内容重新发布为 v{meta.version + 1}
                ，保留全部历史版本。
              </InfoNote>
              <ApprovalFields namespace={meta.namespace} changes={changes} />
            </>
          )}
        </>
      )}
    </Modal>
  )
}

export function DeleteConfig({ meta }: { meta: Meta }) {
  const changes = useChanges()
  const { review, submit } = changes
  const approval = review(meta.namespace)
  return (
    <Modal
      title="移入回收站？"
      description={`${keyOf(meta)} · v${meta.version}`}
      danger
      submit={approval ? '提交审批' : '确认删除'}
      onSubmit={async (fields) =>
        submit(meta, 'delete', {
          expectedVersion: meta.version,
          note: fields.note.trim() || (approval ? '' : '移入回收站'),
        })
      }
    >
      <p>
        {approval ? '审批通过' : '确认'}
        后将停止提供此配置，并向订阅端发送删除通知。后续可在回收站按版本恢复。
      </p>
      <ApprovalFields namespace={meta.namespace} changes={changes} />
    </Modal>
  )
}

export function GrayDecision({ meta, gray, promote }: { meta: Meta; gray: Gray; promote: boolean }) {
  const { api, done } = useConsole()
  const label = promote ? '转为全量' : '撤销灰度'
  return (
    <Modal
      title={label}
      description={keyOf(meta)}
      danger={!promote}
      submit={`确认${label}`}
      onSubmit={async () => {
        const saved = await api.json<Meta>(
          path(meta) + (promote ? '/promote' : '/gray'),
          promote ? 'POST' : 'DELETE',
          { expectedVersion: meta.version, expectedGray: gray.revision },
        )
        done(promote ? '已转为全量' : '已撤销灰度', saved)
      }}
    >
      <p>
        {promote
          ? `所有实例将使用当前灰度内容，生成正式版本 v${meta.version + 1}。`
          : `灰度内容将被移除，所有实例恢复使用正式版本 v${meta.version}。`}
      </p>
      <p className="help">
        {gray.candidate.note}　{gray.candidate.author}　{date(gray.candidate.updated)}
      </p>
    </Modal>
  )
}
