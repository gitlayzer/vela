import { useSpaceGrants } from '@/components/space-grants'
import { Field, FieldError, FieldLabel } from '@/components/ui/field'
import { TokenExpiry, defaultExpiry, expiryISO } from '@/components/token-expiry'
import { ValidatedInput } from '@/components/validated-input'
import { InfoNote } from '@/components/info-note'
import { useRef, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Plus, Search } from 'lucide-react'
import { EmptyState, PageHeading, PageTable } from '@/components/page'
import { CopyButton, DownloadButton, Failure, Loading, Modal, More, type Fields } from '@/components/shared'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import { Checkbox } from '@/components/ui/checkbox'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'
import { Label } from '@/components/ui/label'
import { Separator } from '@/components/ui/separator'
import { TableCell, TableRow } from '@/components/ui/table'
import { Textarea } from '@/components/ui/textarea'
import { useConsole, usePages, useRecord } from '@/console'
import {
  date,
  idHelp,
  roles,
  validID,
  type Catalog,
  type Event,
  type Meta,
  type Space,
  type Status,
  type Token,
} from '@/lib/model'

function SpaceName({ space, current = false }: { space: Space; current?: boolean }) {
  return (
    <div className="min-w-40 max-w-72 space-y-1 wrap-anywhere whitespace-normal">
      <div className="flex flex-wrap items-center gap-2">
        <strong>{space.name}</strong>
        {space.id === 'public' && <Badge variant="outline">默认空间</Badge>}
        {current && <Badge variant="secondary">当前空间</Badge>}
      </div>
      <code className="block text-xs text-muted-foreground">{space.id}</code>
    </div>
  )
}

export function Spaces() {
  const { admin, open, navigate, space } = useConsole()
  const { data, error, refetch } = useRecord<Catalog>(admin ? '/v1/spaces' : undefined)
  if (!admin) return null
  return (
    <div className="min-w-0">
      <PageHeading
        title="空间管理"
        description="管理命名空间和发布策略。空间 ID 创建后不可修改。"
        actions={
          <Button id="spaceAdd" type="button" onClick={() => open({ kind: 'newSpace' })}>
            <Plus aria-hidden="true" />
            新建命名空间
          </Button>
        }
      />
      {error && !data ? (
        <Failure error={error} retry={refetch} />
      ) : !data ? (
        <Loading />
      ) : (
        <>
          <section aria-labelledby="activeSpacesTitle" className="min-w-0 space-y-3">
            <h2 id="activeSpacesTitle">活动空间</h2>
            {data.spaces.length ? (
              <PageTable
                id="spaceList"
                headers={['命名空间', '生效配置', '灰度配置', '已删除', '发布策略', '操作']}
              >
                {data.spaces.map((n) => (
                  <TableRow key={n.id} className="tabular-nums">
                    <TableCell>
                      <SpaceName space={n} current={space?.id === n.id} />
                    </TableCell>
                    <TableCell>{n.count}</TableCell>
                    <TableCell>{n.gray}</TableCell>
                    <TableCell>{n.deleted}</TableCell>
                    <TableCell>
                      {n.requireApproval ? <Badge variant="secondary">双人审批</Badge> : '可直接发布'}
                    </TableCell>
                    <TableCell>
                      <div className="flex items-center justify-end gap-1">
                        <Button
                          type="button"
                          size="sm"
                          variant="ghost"
                          className="text-primary"
                          aria-label={`进入空间 ${n.name}（${n.id}）`}
                          data-space-open={n.id}
                          onClick={() => navigate('configs', n.id)}
                        >
                          进入
                        </Button>
                        <Button
                          type="button"
                          size="sm"
                          variant="ghost"
                          aria-label={`编辑空间 ${n.name}（${n.id}）`}
                          data-space-edit={n.id}
                          onClick={() => open({ kind: 'editSpace', space: n })}
                        >
                          编辑
                        </Button>
                        {n.id !== 'public' && (
                          <Button
                            type="button"
                            variant="ghost"
                            size="sm"
                            className="text-destructive hover:bg-destructive/5 hover:text-destructive"
                            aria-label={`归档空间 ${n.name}（${n.id}）`}
                            data-space-delete={n.id}
                            onClick={() => open({ kind: 'archive', space: n })}
                          >
                            归档
                          </Button>
                        )}
                      </div>
                    </TableCell>
                  </TableRow>
                ))}
              </PageTable>
            ) : (
              <EmptyState title="暂无活动空间" description="新建命名空间后即可添加配置。" />
            )}
          </section>
          <section aria-labelledby="archivedSpacesTitle" className="mt-7 min-w-0 space-y-3">
            <h2 id="archivedSpacesTitle">已归档的空间</h2>
            {data.archived?.length ? (
              <PageTable id="archivedSpaceList" headers={['命名空间', '可恢复配置', '归档时间', '操作']}>
                {data.archived.map((n) => (
                  <TableRow key={n.id} className="tabular-nums">
                    <TableCell>
                      <SpaceName space={n} />
                    </TableCell>
                    <TableCell>{n.affected ?? 0}</TableCell>
                    <TableCell>
                      {n.archivedAt ? <time dateTime={n.archivedAt}>{date(n.archivedAt)}</time> : '—'}
                    </TableCell>
                    <TableCell>
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        aria-label={`恢复空间 ${n.name}（${n.id}）`}
                        data-space-restore={n.id}
                        onClick={() => open({ kind: 'restore', space: n })}
                      >
                        恢复
                      </Button>
                    </TableCell>
                  </TableRow>
                ))}
              </PageTable>
            ) : (
              <EmptyState title="暂无已归档空间" description="归档后可在这里恢复空间和随之下线的配置。" />
            )}
          </section>
        </>
      )}
    </div>
  )
}

function ArchiveConsent({ count }: { count: number }) {
  const [missing, setMissing] = useState(false)
  return (
    <div className="space-y-2">
      <Label
        htmlFor="spaceInclude"
        className="cursor-pointer items-start rounded-lg border p-3 leading-5"
        onInvalid={(event) => {
          // Radix 的隐藏输入负责原生表单校验，焦点应回到可见的复选框。
          event.preventDefault()
          setMissing(true)
          event.currentTarget.control?.focus()
        }}
      >
        <Checkbox
          id="spaceInclude"
          name="include"
          required
          className="mt-0.5"
          aria-invalid={missing}
          aria-describedby={missing ? 'spaceIncludeError' : undefined}
          onCheckedChange={() => setMissing(false)}
        />
        我确认将空间和 {count} 条生效配置一起归档
      </Label>
      {missing && <FieldError id="spaceIncludeError">请先确认随空间一起归档生效配置。</FieldError>}
    </div>
  )
}

const spaceTitles = {
  newSpace: '新建命名空间',
  editSpace: '编辑命名空间',
  archive: '归档命名空间',
  restore: '恢复命名空间',
}
export function SpaceEditor({ mode, space: n }: { mode: keyof typeof spaceTitles; space?: Space }) {
  const { admin, api, view, done, navigate } = useConsole()
  const client = useQueryClient()
  if (!admin) return null
  const archive = mode === 'archive'
  const restore = mode === 'restore'
  const editing = mode === 'editSpace'
  async function submit(fields: Fields) {
    let result: Space
    if (archive || restore) {
      if (fields.confirmId !== n!.id) throw new Error('空间 ID 不匹配，未执行操作。')
      result = await api.json<Space>(
        `/v1/spaces/${n!.id}${restore ? '/restore' : ''}`,
        restore ? 'POST' : 'DELETE',
        {
          expectedVersion: n!.version,
          confirmId: fields.confirmId,
          includeConfigs: !!fields.include,
        },
      )
    } else {
      const name = fields.name.trim()
      if (!name) throw new Error('请输入空间名称。')
      if (!editing && !validID.test(fields.id.trim())) throw new Error(`请检查空间 ID。${idHelp}`)
      result = editing
        ? await api.json<Space>(`/v1/spaces/${n!.id}`, 'PATCH', {
            name,
            expectedVersion: n!.version,
            requireApproval: !!fields.approval,
          })
        : await api.json<Space>('/v1/spaces', 'POST', { name, id: fields.id.trim() })
    }
    if (mode === 'newSpace' && view !== 'spaces') {
      // 快捷新建时先更新空间目录，避免导航时将新空间识别为无效空间。
      await client.refetchQueries({ queryKey: ['/v1/spaces'] })
      navigate('configs', result.id)
    }
    done(
      editing ? '已保存空间设置' : `已${archive ? '归档' : restore ? '恢复' : '创建'}空间 ${result.name}`,
      undefined,
      undefined,
      `space/${result.id}/${result.version}`,
    )
  }
  return (
    <Modal
      title={spaceTitles[mode]}
      description={n ? `${n.name} / ${n.id}` : '空间用于隔离不同环境的配置与访问权限。'}
      danger={archive}
      submit={archive ? '确认归档' : restore ? '确认恢复' : editing ? '保存修改' : '创建空间'}
      onSubmit={submit}
    >
      {archive || restore ? (
        <>
          <InfoNote>
            {archive
              ? `此空间内 ${n!.count} 条生效配置将同时下线，订阅端会收到删除通知。历史和已删除配置仍保留。`
              : `将重新发布随空间归档的 ${n!.affected ?? 0} 条配置。之前单独删除的配置不会恢复。`}
          </InfoNote>
          {archive && !!n!.count && <ArchiveConsent count={n!.count} />}
          <Field className="field">
            <FieldLabel htmlFor="spaceConfirmId">输入空间 ID 确认操作</FieldLabel>
            <ValidatedInput
              issue="请输入空间 ID 确认操作。"
              id="spaceConfirmId"
              name="confirmId"
              required
              autoComplete="off"
              spellCheck={false}
            />
          </Field>
        </>
      ) : (
        <>
          <Field className="field">
            <FieldLabel htmlFor="spaceNameInput">空间名称</FieldLabel>
            <ValidatedInput
              issue="请输入空间名称。"
              id="spaceNameInput"
              name="name"
              maxLength={40}
              data-initial-focus
              required
              defaultValue={n?.name}
              placeholder="输入空间名称"
            />
          </Field>
          {editing ? (
            <div className="flex items-start gap-2 rounded-lg border p-3">
              <Checkbox
                id="spaceApproval"
                name="approval"
                className="mt-0.5"
                defaultChecked={n!.requireApproval}
                aria-describedby="spaceApprovalHelp"
              />
              <div className="min-w-0">
                <Label htmlFor="spaceApproval" className="cursor-pointer leading-5">
                  要求双人审批
                </Label>
                <small id="spaceApprovalHelp" className="mt-1 block">
                  发布、删除和回滚需由其他管理员审批。受保护空间不能直接灰度发布、导入或归档。
                </small>
              </div>
            </div>
          ) : (
            <Field className="field">
              <FieldLabel htmlFor="spaceIdInput">空间 ID</FieldLabel>
              <ValidatedInput
                issue="请填写有效的空间 ID。"
                id="spaceIdInput"
                pattern={validID.source}
                name="id"
                maxLength={128}
                required
                spellCheck={false}
                aria-describedby="spaceIdHelp"
                placeholder="设置唯一且不可变的 ID"
              />
              <small id="spaceIdHelp">{idHelp}</small>
            </Field>
          )}
        </>
      )}
    </Modal>
  )
}

type TokenAction = { kind: 'mint' } | { kind: 'revoke'; token: Token }

function TokenDialog({
  action,
  onClose,
  refresh,
}: {
  action: TokenAction
  onClose: () => void
  refresh: () => Promise<unknown>
}) {
  const { api, notice } = useConsole()
  const grants = useSpaceGrants('token')
  const [expires, setExpires] = useState<string | undefined>(defaultExpiry)
  const [issued, setIssued] = useState<{ name: string; token: string }>()
  const back = { cancelId: 'tokenBack', onCancel: onClose }
  if (issued)
    return (
      <Modal
        key="issued"
        title="保存访问令牌"
        description={`${issued.name} 已签发。此令牌仅展示一次，请立即保存到密码管理器。`}
        {...back}
      >
        <div className="field">
          <Label htmlFor="tokenSecret">访问令牌</Label>
          <Textarea
            id="tokenSecret"
            value={issued.token}
            data-initial-focus
            readOnly
            spellCheck={false}
            autoComplete="off"
            className="min-w-0 font-mono break-all"
            onFocus={(event) => event.target.select()}
          />
        </div>
        <div>
          <CopyButton id="tokenCopy" value={issued.token} label="复制令牌" />
        </div>
        <p className="help">使用后请清空剪贴板。令牌丢失后需撤销并重新签发。</p>
      </Modal>
    )
  if (action.kind === 'mint')
    return (
      <Modal
        key="mint"
        title="签发访问令牌"
        description="仅供应用读取和订阅授权空间的配置，不能登录控制台。"
        submit="签发令牌"
        submitId="tokenMint"
        {...back}
        wide
        onSubmit={async (fields, data) => {
          const spaces = grants.read(data)
          if (!spaces) return
          const result = await api.json<Token & { token: string }>('/v1/tokens', 'POST', {
            name: fields.name.trim(),
            role: 'app',
            spaces,
            expiresAt: expiryISO(expires),
          })
          setIssued({ name: result.name, token: result.token })
          void refresh()
        }}
      >
        <Field className="field">
          <FieldLabel htmlFor="tokenName">令牌名称</FieldLabel>
          <ValidatedInput
            issue="请输入令牌名称。"
            id="tokenName"
            name="name"
            data-initial-focus
            maxLength={64}
            required
            aria-describedby="tokenNameHelp"
          />
          <small id="tokenNameHelp">可用中英文、数字和 _ . - @，撤销后不能复用。</small>
        </Field>
        {grants.fields}
        <TokenExpiry value={expires} onChange={setExpires} />
      </Modal>
    )
  const { token } = action
  return (
    <Modal
      key="revoke"
      title="撤销访问令牌？"
      description={token.name}
      danger
      submit="确认撤销"
      submitId="tokenRevokeConfirm"
      {...back}
      onSubmit={async () => {
        await api.json(`/v1/tokens/${token.id}`, 'DELETE')
        await refresh()
        onClose()
        notice('已撤销访问令牌', 'success', `revoke/${token.id}`)
      }}
    >
      <p>授权空间：{token.spaces.join('、')}</p>
      <p>撤销后此令牌立即失效，已有订阅会断开。此操作无法撤回。</p>
    </Modal>
  )
}

export function Tokens() {
  const context = useConsole()
  const list = useRecord<Token[]>(context.admin ? '/v1/tokens' : undefined)
  const [action, setAction] = useState<TokenAction | null>(null)
  const [search, setSearch] = useState('')
  const newButton = useRef<HTMLButtonElement>(null)
  const trigger = useRef<HTMLButtonElement | null>(null)
  if (!context.admin) return null

  const query = search.trim().toLowerCase()
  const tokens = query
    ? list.data?.filter((token) =>
        [token.name, roles[token.role], ...token.spaces].some((text) => text.toLowerCase().includes(query)),
      )
    : list.data
  function close() {
    setAction(null)
    requestAnimationFrame(() => {
      const target = trigger.current?.isConnected ? trigger.current : newButton.current
      target?.focus()
    })
  }
  return (
    <div className="min-w-0">
      <PageHeading
        title="权限管理"
        description="签发用于应用接入的只读令牌。人员的角色和空间权限请前往用户管理设置。"
        actions={
          <Button
            ref={newButton}
            type="button"
            id="tokenNew"
            onClick={(event) => {
              trigger.current = event.currentTarget
              setAction({ kind: 'mint' })
            }}
          >
            <Plus aria-hidden="true" />
            签发令牌
          </Button>
        }
      />
      <section id="tokenList" aria-labelledby="tokenListTitle" className="min-w-0 space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <h2 id="tokenListTitle">访问令牌</h2>
          <div className="relative w-full min-w-0 sm:max-w-xs">
            <Label htmlFor="tokenSearch" className="sr-only">
              搜索令牌名称、角色或空间 ID
            </Label>
            <InputGroup className="bg-background">
              <InputGroupAddon>
                <Search aria-hidden="true" />
              </InputGroupAddon>
              <InputGroupInput
                id="tokenSearch"
                type="search"

                placeholder="搜索令牌名称、角色或空间 ID"
                value={search}
                onChange={(event) => setSearch(event.target.value)}
              />
            </InputGroup>
          </div>
        </div>
        {list.error ? (
          <Failure error={list.error} retry={list.refetch} />
        ) : !tokens ? (
          <Loading />
        ) : !tokens.length ? (
          <EmptyState
            title={query ? '未找到匹配的令牌' : '暂无访问令牌'}
            description={query ? '请尝试其他名称、角色或空间 ID。' : '签发令牌后可在这里查看权限和有效期。'}
          />
        ) : (
          <PageTable id="tokenTable" headers={['令牌名称', '角色', '授权空间', '签发时间', '到期时间', '操作']}>
            {tokens.map((token) => (
              <TableRow key={token.id} data-token-id={token.id} className="tabular-nums">
                <TableCell>
                  <strong className="block min-w-28 max-w-56 wrap-anywhere whitespace-normal">
                    {token.name}
                  </strong>
                </TableCell>
                <TableCell>
                  <Badge variant="secondary">{roles[token.role]}</Badge>
                </TableCell>
                <TableCell>
                  <code className="block min-w-32 max-w-72 text-xs leading-5 wrap-anywhere whitespace-normal">
                    {token.spaces.join('、')}
                  </code>
                </TableCell>
                <TableCell>
                  <time dateTime={token.createdAt}>{date(token.createdAt)}</time>
                </TableCell>
                <TableCell>
                  {token.expiresAt ? (
                    <div className="flex flex-col items-start gap-1">
                      <time dateTime={token.expiresAt}>{date(token.expiresAt)}</time>
                      {Date.parse(token.expiresAt) <= Date.now() && <Badge variant="outline">已到期</Badge>}
                    </div>
                  ) : (
                    '长期有效'
                  )}
                </TableCell>
                <TableCell>
                  <Button
                    variant="ghost"
                    size="sm"
                    type="button"
                    className="text-destructive hover:bg-destructive/5 hover:text-destructive"
                    data-revoke-token={token.id}
                    aria-label={`撤销 ${token.name}`}
                    onClick={(event) => {
                      trigger.current = event.currentTarget
                      setAction({ kind: 'revoke', token })
                    }}
                  >
                    撤销
                  </Button>
                </TableCell>
              </TableRow>
            ))}
          </PageTable>
        )}
      </section>
      {action && (
        // 弹窗的关闭按钮和 Esc 通过 open(null) 退出，令牌操作只需关闭本页弹窗。
        <TokenDialog action={action} onClose={close} refresh={list.refetch} />
      )}
    </div>
  )
}

export function Transfer() {
  const { api, space, publisher, done, navigate } = useConsole()
  const enabled = publisher && !space!.requireApproval
  const ns = space!.id
  async function upload(_: Fields, form: FormData) {
    const file = form.get('file')
    if (!(file instanceof File) || !file.size || file.size > 25 * 1024 * 1024)
      throw new Error('请选择不超过 25 MiB 的非空 JSON 文件。')
    let data
    try {
      data = JSON.parse(await file.text())
    } catch {
      throw new Error('JSON 文件格式错误。')
    }
    if (data?.schema !== 1 || !Array.isArray(data.items) || !data.items.length || data.items.length > 500)
      throw new Error('需要包含 1 到 500 条配置的 Vela schema 1 文件。')
    // Rebuild the request from allowed fields, so input cannot override the create-only precondition.
    const items = data.items.map((item: Record<string, unknown>, index: number) => {
      if (
        !item ||
        typeof item.content !== 'string' ||
        typeof item.format !== 'string' ||
        typeof item.dataId !== 'string' ||
        typeof item.group !== 'string' ||
        item.expectedVersion ||
        Object.keys(item).some((k) => !['group', 'dataId', 'format', 'content', 'expectedVersion'].includes(k))
      ) {
        throw new Error(`第 ${index + 1} 条配置格式不正确。只允许新建，不能覆盖已有配置。`)
      }
      return {
        group: item.group,
        dataId: item.dataId,
        format: item.format,
        content: item.content,
        expectedVersion: 0,
      }
    })
    const rows = await api.json<Meta[]>(`/v1/import?namespace=${ns}`, 'POST', { schema: 1, items })
    navigate('configs', ns)
    done(`已导入 ${rows.length} 条配置`)
  }
  return (
    <Modal
      title="导入 / 导出"
      description={`${space!.name} / ${ns}`}
      submit={enabled ? '确认导入' : undefined}
      onSubmit={enabled ? upload : undefined}
    >
      <h3>导出当前配置</h3>
      <p className="help">仅导出当前空间的非敏感生效配置，不含敏感项、历史和灰度版本。JSON 文件为明文，请妥善保管。</p>
      <DownloadButton id="exportJson" url={`/v1/export?namespace=${ns}`} name={`vela-${ns}.json`}>
        导出 JSON
      </DownloadButton>
      <div className="border-t pt-5">
        <h3>批量导入</h3>
      </div>
      {enabled ? (
        <>
          <p className="help">
            仅新建，不覆盖现有配置。单批最多 500 条，正文合计不超过 4 MiB。任何一条出错，全批不写入。
          </p>
          <Field className="field">
            <FieldLabel htmlFor="upload">选择 Vela JSON 文件</FieldLabel>
            <ValidatedInput
              issue="请先选择要导入的 JSON 文件。"
              id="upload"
              className="h-10 cursor-pointer py-1 file:mr-3 file:cursor-pointer file:rounded-sm file:bg-secondary file:px-3 file:text-secondary-foreground"
              type="file"
              name="file"
              required
              accept=".json,application/json"
            />
          </Field>
        </>
      ) : (
        <p className="help">当前角色或审批策略不允许直接导入。</p>
      )}
    </Modal>
  )
}

function ServiceStatus() {
  const { data: status, error, refetch } = useRecord<Status>('/v1/status')
  if (error) return <Failure error={error} retry={refetch} />
  if (!status) return <Loading />
  return (
    <Card className="min-w-0 gap-4 py-5 shadow-none">
      <CardContent className="flex flex-wrap items-center gap-3 px-4 sm:px-6">
        <h2 className="min-w-0 wrap-anywhere">Vela {status.version}</h2>
        <Badge variant={status.ready ? 'secondary' : 'destructive'} role="status">
          {status.ready ? '服务就绪' : '服务未就绪'}
        </Badge>
      </CardContent>
      <Separator />
      <CardContent className="px-4 sm:px-6">
        <dl className="grid grid-cols-1 gap-x-10 gap-y-3 tabular-nums sm:grid-cols-2 [&>div]:flex [&>div]:justify-between [&>div]:gap-3 [&_dt]:shrink-0 [&_dt]:text-muted-foreground [&_dd]:text-right [&_dd]:font-medium">
          <div>
            <dt>存储引擎</dt>
            <dd>{status.storage === 'postgresql' ? 'PostgreSQL' : status.storage}</dd>
          </div>
          <div>
            <dt>正文加密</dt>
            <dd>{status.encrypted ? '已开启' : '未开启'}</dd>
          </div>
          <div>
            <dt>订阅连接</dt>
            <dd>
              {status.streams} / {status.maxStreams}
            </dd>
          </div>
          {status.connections !== undefined && status.poolMax !== undefined && (
            <div>
              <dt>数据库连接</dt>
              <dd>
                {status.connections} / {status.poolMax}
              </dd>
            </div>
          )}
        </dl>
      </CardContent>
    </Card>
  )
}

function OperationHistory() {
  const events = usePages<Event>('/v1/spaces/history', (row) => row.id)
  return (
    <section id="opsList" aria-labelledby="opsTitle" className="mt-7 min-w-0 space-y-3">
      <div>
        <h2 id="opsTitle">空间和治理操作</h2>
        <p className="help mt-1">配置版本变更请查看「发布记录」。</p>
      </div>
      {events.isPending ? (
        <Loading />
      ) : events.rows.length ? (
        <PageTable id="opsTable" headers={['操作', '命名空间', '详情', '操作人', '操作时间']}>
          {events.rows.map((row) => (
            <TableRow key={row.id}>
              <TableCell className="font-medium">{row.action}</TableCell>
              <TableCell>
                {row.namespace ? (
                  <code className="block min-w-24 max-w-52 text-xs wrap-anywhere whitespace-normal">
                    {row.namespace}
                  </code>
                ) : (
                  '全局'
                )}
              </TableCell>
              <TableCell className="min-w-48 max-w-md wrap-anywhere whitespace-normal">{row.detail}</TableCell>
              <TableCell className="min-w-24 max-w-48 wrap-anywhere whitespace-normal">{row.actor}</TableCell>
              <TableCell>
                <time dateTime={row.updated} className="tabular-nums">
                  {date(row.updated)}
                </time>
              </TableCell>
            </TableRow>
          ))}
        </PageTable>
      ) : (
        !events.error && (
          <EmptyState title="暂无操作记录" description="用户、空间、应用令牌和审批等操作会记录在这里。" />
        )
      )}
      {events.error && <Failure error={events.error} retry={events.refetch} />}
      <More result={events} id="opMore">
        更早记录
      </More>
    </section>
  )
}

export function Ops() {
  const { admin } = useConsole()
  if (!admin) return null
  return (
    <div className="min-w-0">
      <PageHeading
        title="系统与审计"
        description="加密逻辑备份包含全部空间、历史及授权数据。请将 .vela 文件与加密密钥分开存放。"
        actions={
          <DownloadButton
            id="backupDb"
            url="/v1/backup"
            name={`vela-${new Date().toISOString().slice(0, 10)}.vela`}
          >
            下载备份
          </DownloadButton>
        }
      />
      <ServiceStatus />
      <OperationHistory />
    </div>
  )
}
