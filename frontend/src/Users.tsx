import { useRef, useState } from 'react'
import { ArrowLeft, BellRing, KeyRound, Plus, Search, UserRoundPlus } from 'lucide-react'
import { Choice } from '@/components/choice'
import { InfoNote } from '@/components/info-note'
import { EmptyState, PageHeading, PageTable } from '@/components/page'
import { PasswordField, passwordHelp, passwordIssue } from '@/components/password'
import { CopyButton, Failure, Loading, Modal } from '@/components/shared'
import { ValidatedInput } from '@/components/validated-input'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { useSpaceGrants } from '@/components/space-grants'
import { Field, FieldError, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'
import { Label } from '@/components/ui/label'
import { TableCell, TableRow } from '@/components/ui/table'
import { useConsole, useRecord } from '@/console'
import { date, roles, type Channel, type User } from '@/lib/model'

const rights = {
  editor: '可提交和撤回变更申请，审批通过后发布。',
  publisher: '可处理他人的申请，在未开启双人审批的空间可直接发布、导入、回滚和管理灰度。',
  viewer: '可查看和导出非敏感配置、查阅历史，不能提交变更或审批。',
  auditor: '只读查看全部登录记录与安全审计，不授予任何配置空间或他人会话管理权。',
}
const withdrawals = '失去提交权或审批权的待审申请将自动撤回，原因和操作人会保留在申请详情中。'
const kinds = { feishu: '飞书', lark: 'Lark' }
const deliveries = {
  pending: '等待发送',
  sending: '正在发送',
  sent: '发送成功',
  failed: '发送失败',
  cancelled: '已取消',
}

type UserAction = { kind: 'new' } | { kind: 'edit' | 'reset' | 'disable' | 'enable'; user: User }
type ChannelAction = { kind: 'bind' } | { kind: 'remove' | 'alert'; channel: Channel }
type Issued = { user: User; temporaryPassword: string }

function useDialog<T>() {
  const [action, setAction] = useState<T>()
  const trigger = useRef<HTMLElement | null>(null)
  function show(next: T, element: HTMLElement) {
    trigger.current = element
    setAction(next)
  }
  function close() {
    setAction(undefined)
    requestAnimationFrame(() => {
      if (trigger.current?.isConnected) trigger.current.focus()
    })
  }
  return { action, show, close }
}

export function Users({ name }: { name?: string }) {
  const { channels } = useConsole()
  const list = useRecord<User[]>('/v1/users')
  const [search, setSearch] = useState('')
  const { action, show, close } = useDialog<UserAction>()
  const query = search.trim().toLowerCase()
  const users = list.data?.filter((user) =>
    [user.name, roles[user.role], ...(user.spaces ?? [])].some((text) => text.toLowerCase().includes(query)),
  )
  if (name) {
    const user = list.data?.find((u) => u.name === name)
    return (
      <>
        <PageHeading
          title="通知渠道"
          description={`管理 ${name} 收到指定审批申请时使用的通知渠道。`}
          actions={
            <Button variant="outline" onClick={() => channels()}>
              <ArrowLeft />
              返回用户管理
            </Button>
          }
        />
        {list.error ? (
          <Failure error={list.error} retry={list.refetch} />
        ) : list.isPending ? (
          <Loading />
        ) : user ? (
          <Channels key={name} name={name} />
        ) : (
          <EmptyState title="未找到用户" description="请返回用户管理，确认账号是否存在。" />
        )}
      </>
    )
  }
  return (
    <>
      <PageHeading
        title="用户管理"
        description="分配角色和命名空间，管理登录权限与审批通知。"
        actions={
          <Button id="userNew" onClick={(event) => show({ kind: 'new' }, event.currentTarget)}>
            <UserRoundPlus />
            新建用户
          </Button>
        }
      />
      <section aria-labelledby="userListTitle" className="min-w-0 space-y-3">
        <div className="lineup">
          <h2 id="userListTitle">控制台账号</h2>
          <div className="w-full min-w-0 sm:max-w-xs">
            <Label htmlFor="userSearch" className="sr-only">
              搜索用户名、角色或空间 ID
            </Label>
            <InputGroup className="bg-background">
              <InputGroupAddon>
                <Search aria-hidden="true" />
              </InputGroupAddon>
              <InputGroupInput
                id="userSearch"
                type="search"
                placeholder="搜索用户名、角色或空间 ID"
                value={search}
                onChange={(event) => setSearch(event.target.value)}
              />
            </InputGroup>
          </div>
        </div>
        {list.error ? (
          <Failure error={list.error} retry={list.refetch} />
        ) : !users ? (
          <Loading />
        ) : !users.length ? (
          <EmptyState title="未找到匹配的用户" description="请检查用户名，或按角色、空间 ID 搜索。" />
        ) : (
          <PageTable id="userTable" headers={['用户名', '角色', '授权空间', '账号状态', '操作']}>
            {users.map((user) => (
              <TableRow key={user.name} data-user={user.name}>
                <TableCell className="max-w-56 whitespace-normal">
                  <strong className="block wrap-anywhere">{user.name}</strong>
                  <small className="mt-1 block tabular-nums">
                    创建于 {date(user.createdAt).slice(0, 10)}
                  </small>
                </TableCell>
                <TableCell>{roles[user.role]}</TableCell>
                <TableCell className="max-w-56 whitespace-normal">
                  {user.role === 'admin' ? (
                    '全部空间'
                  ) : (
                    <code className="text-xs wrap-anywhere">
                      {user.role === 'auditor' ? '不授权配置空间' : user.spaces.join('、')}
                    </code>
                  )}
                </TableCell>
                <TableCell>
                  <Badge variant={user.disabled ? 'outline' : 'secondary'}>
                    {user.disabled ? '已停用' : user.mustChange ? '待改密' : '正常'}
                  </Badge>
                </TableCell>
                <TableCell>
                  <div className="flex flex-wrap justify-end gap-x-1 gap-y-2">
                    <Button
                      size="sm"
                      variant="link"
                      className="px-2"
                      data-do="channels"
                      onClick={() => channels(user.name)}
                    >
                      通知渠道
                    </Button>
                    {user.role !== 'admin' && (
                      <>
                        <Button
                          size="sm"
                          variant="ghost"
                          className="px-2"
                          data-do="edit"
                          onClick={(event) => show({ kind: 'edit', user }, event.currentTarget)}
                        >
                          编辑
                        </Button>
                        <Button
                          size="sm"
                          variant="ghost"
                          className="px-2"
                          data-do="reset"
                          onClick={(event) => show({ kind: 'reset', user }, event.currentTarget)}
                        >
                          重置密码
                        </Button>
                        <Button
                          size="sm"
                          variant="ghost"
                          data-do={user.disabled ? 'enable' : 'disable'}
                          className={
                            user.disabled
                              ? 'px-2'
                              : 'px-2 text-destructive hover:bg-destructive/5 hover:text-destructive'
                          }
                          onClick={(event) =>
                            show({ kind: user.disabled ? 'enable' : 'disable', user }, event.currentTarget)
                          }
                        >
                          {user.disabled ? '启用' : '停用'}
                        </Button>
                      </>
                    )}
                  </div>
                </TableCell>
              </TableRow>
            ))}
          </PageTable>
        )}
      </section>
      {action && !name && <UserDialog action={action} close={close} refresh={list.refetch} />}
    </>
  )
}

function UserDialog({
  action,
  close,
  refresh,
}: {
  action: UserAction
  close: () => void
  refresh: () => Promise<unknown>
}) {
  const { api, notice } = useConsole()
  const user = action.kind === 'new' ? undefined : action.user
  const [role, setRole] = useState(user?.role ?? 'editor')
  const grants = useSpaceGrants('user', user?.spaces)
  const [issued, setIssued] = useState<Issued>()
  const url = user ? `/v1/users/${encodeURIComponent(user.name)}` : '/v1/users'
  const back = { onCancel: close, cancelLabel: '取消' }
  async function save(spaces: string[], disabled: boolean, message: string) {
    if (!user) return
    await api.json(url, 'PATCH', { role, spaces, disabled, version: user.version })
    notice(`${message} ${user.name}`, 'success', `user/${user.name}/${user.version}`)
    close()
    void refresh()
  }
  if (issued)
    return (
      <Modal
        key="issued"
        title="保存临时密码"
        onCancel={close}
        cancelLabel="完成"
        description={`${issued.user.name} 的临时密码仅在此展示一次。请通过安全渠道交给本人。`}
      >
        <Field className="field">
          <FieldLabel htmlFor="temporaryPassword">临时密码</FieldLabel>
          <Input
            id="temporaryPassword"
            data-initial-focus
            readOnly
            value={issued.temporaryPassword}
            className="font-mono"
            spellCheck={false}
            autoComplete="off"
            onFocus={(event) => event.target.select()}
          />
        </Field>
        <div>
          <CopyButton id="passwordCopy" value={issued.temporaryPassword} label="复制临时密码" />
        </div>
        <p className="help">用户登录后必须先修改密码。请及时清空剪贴板，遗失后需要重置密码。</p>
      </Modal>
    )
  if (action.kind === 'reset')
    return (
      <Modal
        key="reset"
        title="重置密码？"
        description={action.user.name}
        danger
        submit="确认重置"
        {...back}
        onSubmit={async () => {
          const result = await api.json<Issued>(`${url}/reset`, 'POST', { version: action.user.version })
          setIssued(result)
          void refresh()
        }}
      >
        <p>旧密码和所有登录会话将立即失效。系统会生成临时密码，用户下次登录时必须改密。</p>
        <p className="help">重置密码不会撤回待审申请，也不会重新启用已停用账号。</p>
      </Modal>
    )
  if (action.kind === 'disable' || action.kind === 'enable') {
    const disable = action.kind === 'disable'
    const verb = disable ? '停用' : '启用'
    return (
      <Modal
        title={`${verb}账号？`}
        description={action.user.name}
        danger={disable}
        submit={`确认${verb}`}
        {...back}
        onSubmit={() => save(action.user.spaces, disable, `已${verb}`)}
      >
        <p>
          {disable
            ? `该用户将立即退出，无法再登录。${withdrawals}`
            : '恢复此账号的登录权限。已撤回的申请不会恢复。'}
        </p>
      </Modal>
    )
  }
  return (
    <Modal
      title={user ? '编辑用户' : '新建用户'}
      wide
      {...back}
      description={
        user ? `修改 ${user.name} 的权限后，该用户需重新登录。` : '账号创建后，系统将生成一次性展示的临时密码。'
      }
      submit={user ? '保存修改' : '创建用户'}
      submitId="userSubmit"
      onSubmit={async (fields, data) => {
        const spaces = role === 'auditor' ? [] : grants.read(data)
        if (!spaces) return
        if (user) return save(spaces, user.disabled, '已更新用户')
        const result = await api.json<Issued>(url, 'POST', { name: fields.name.trim(), role, spaces })
        setIssued(result)
        void refresh()
      }}
    >
      <div className="field-row">
        <Field className="field">
          <FieldLabel htmlFor="userName">用户名</FieldLabel>
          <ValidatedInput
            id="userName"
            name="name"
            defaultValue={user?.name}
            disabled={!!user}
            data-initial-focus={!user || undefined}
            maxLength={48}
            required
            autoComplete="off"
            autoCapitalize="none"
            pattern={String.raw`[a-z][a-z0-9_.\-]{2,47}`}
            spellCheck={false}
            aria-describedby="userNameHelp"
            issue="请输入符合规则的用户名。"
          />
          <small id="userNameHelp">
            {user ? '用户名不可修改。' : '3 至 48 位，以小写字母开头，可用小写字母、数字、下划线、点和短横线。'}
          </small>
        </Field>
        <Field className="field">
          <FieldLabel htmlFor="userRole">角色</FieldLabel>
          <Choice
            id="userRole"
            value={role}
            aria-describedby="userRoleHelp"
            onChange={(id) => setRole(id as keyof typeof rights)}
            options={Object.keys(rights).map((id) => [id, roles[id as keyof typeof rights]])}
          />
          <small id="userRoleHelp" aria-live="polite">
            {role !== 'admin' && rights[role]}
          </small>
        </Field>
      </div>
      {role !== 'auditor' && grants.fields}
      {user && <InfoNote>{withdrawals}</InfoNote>}
    </Modal>
  )
}

export function Account() {
  const {
    catalog: { principal },
    api,
    passwordChanged,
  } = useConsole()
  const { action: changing, show, close } = useDialog<boolean>()
  const [issue, setIssue] = useState<ReturnType<typeof passwordIssue>>()
  return (
    <>
      <PageHeading
        title="个人设置"
        badge={<Badge variant="outline">{roles[principal.role]}</Badge>}
        description={`${principal.name} · ${principal.role === 'admin' ? '全部空间' : principal.spaces.join('、') || '暂无可用空间'}`}
        actions={
          <Button
            id="changePassword"
            variant="outline"
            onClick={(event) => {
              setIssue(undefined)
              show(true, event.currentTarget)
            }}
          >
            <KeyRound />
            修改密码
          </Button>
        }
      />
      {principal.role !== 'auditor' && <Channels name={principal.name} />}
      {changing && (
        <Modal
          title="修改密码"
          description="修改后所有会话将失效，请使用新密码重新登录。"
          submit="修改密码"
          onCancel={close}
          cancelLabel="取消"
          onSubmit={async ({ currentPassword, newPassword, confirmPassword }) => {
            const issue = passwordIssue(currentPassword, newPassword, confirmPassword)
            setIssue(issue)
            if (issue) {
              requestAnimationFrame(() => document.getElementById(issue.field)?.focus())
              return
            }
            await api.json('/v1/password', 'POST', { currentPassword, newPassword })
            passwordChanged()
          }}
        >
          <div
            className="space-y-4"
            onChange={() => {
              if (issue) setIssue(undefined)
            }}
          >
            <PasswordField
              id="currentPassword"
              errorId={issue?.field === 'currentPassword' ? 'passwordError' : undefined}
            />
            <div className="space-y-2">
              <PasswordField
                id="newPassword"
                errorId={issue?.field === 'newPassword' ? 'passwordError' : undefined}
              />
              <small id="passwordHelp">{passwordHelp}</small>
            </div>
            <PasswordField
              id="confirmPassword"
              errorId={issue?.field === 'confirmPassword' ? 'passwordError' : undefined}
            />
            {issue && <FieldError id="passwordError">{issue.message}</FieldError>}
          </div>
        </Modal>
      )}
    </>
  )
}

function Channels({ name }: { name: string }) {
  const { api, notice } = useConsole()
  const url = `/v1/users/${encodeURIComponent(name)}/channels`
  const list = useRecord<Channel[]>(url)
  const { action, show, close } = useDialog<ChannelAction>()
  const [kind, setKind] = useState<Channel['kind']>('feishu')
  const add = useRef<HTMLButtonElement>(null)
  return (
    <section aria-labelledby="channelTitle" className="min-w-0 space-y-4">
      <div className="lineup">
        <div className="min-w-0">
          <h2 id="channelTitle">审批通知渠道</h2>
          <p className="help mt-1.5">
            指定 {name}{' '}
            审批时，系统会通知所有已绑定渠道。未绑定时，可在「变更审批」中查看申请。每个账号最多绑定 8
            个渠道。
            {name === 'admin' && '可单独开启账号锁定告警，向选中渠道发送账号、时间和事件编号。'}
          </p>
        </div>
        <Button
          id="channelNew"
          ref={add}
          disabled={(list.data?.length ?? 0) >= 8}
          onClick={(event) => {
            setKind('feishu')
            show({ kind: 'bind' }, event.currentTarget)
          }}
        >
          <Plus />
          绑定渠道
        </Button>
      </div>
      {list.error ? (
        <Failure error={list.error} retry={list.refetch} />
      ) : !list.data ? (
        <Loading />
      ) : !list.data.length ? (
        <EmptyState
          icon={<BellRing />}
          title="尚未绑定通知渠道"
          description="在飞书或 Lark 群内添加自定义机器人，然后使用机器人的 Webhook 地址绑定。"
        />
      ) : (
        <PageTable id="channelTable" headers={['渠道名称', '平台', '绑定时间', '最近投递', '操作']}>
          {list.data.map((channel) => (
            <TableRow key={channel.id} data-channel={channel.id}>
              <TableCell className="max-w-60 font-medium wrap-anywhere whitespace-normal">
                {channel.name}
              </TableCell>
              <TableCell>{kinds[channel.kind]}</TableCell>
              <TableCell>
                <time dateTime={channel.createdAt}>{date(channel.createdAt)}</time>
              </TableCell>
              <TableCell>
                <Badge variant={channel.status === 'failed' ? 'destructive' : 'outline'}>
                  {channel.status ? deliveries[channel.status] : '暂无通知'}
                </Badge>
                {!!channel.attempts && <small className="mt-1 block">尝试 {channel.attempts} 次</small>}
              </TableCell>
              <TableCell>
                {name === 'admin' && (
                  <Button
                    size="sm"
                    variant="outline"
                    data-do="alert"
                    onClick={(event) => show({ kind: 'alert', channel }, event.currentTarget)}
                  >
                    {channel.securityAlerts ? '关闭锁定告警' : '启用锁定告警'}
                  </Button>
                )}
                <Button
                  size="sm"
                  variant="ghost"
                  data-do="unbind"
                  className="text-destructive hover:bg-destructive/5 hover:text-destructive"
                  onClick={(event) => show({ kind: 'remove', channel }, event.currentTarget)}
                >
                  解绑
                </Button>
              </TableCell>
            </TableRow>
          ))}
        </PageTable>
      )}
      {action?.kind === 'alert' && (
        <Modal
          title={action.channel.securityAlerts ? '关闭锁定告警？' : '启用锁定告警？'}
          description={action.channel.name}
          submit="确认"
          onCancel={close}
          cancelLabel="取消"
          onSubmit={async () => {
            await api.json('/v1/security/channel', 'POST', {
              id: action.channel.id,
              enabled: !action.channel.securityAlerts,
            })
            close()
            void list.refetch()
            notice('锁定告警设置已更新')
          }}
        >
          <p>只发送账号、锁定时间和事件编号。请确保接收群成员有权查看这些信息。关闭后将取消未发送的告警。</p>
        </Modal>
      )}
      {action?.kind === 'bind' && (
        <Modal
          title="绑定通知渠道"
          description={`为 ${name} 添加群机器人。请确认群成员有权查看审批通知。`}
          submit="确认绑定"
          onCancel={close}
          cancelLabel="取消"
          onSubmit={async (fields) => {
            await api.json(url, 'POST', {
              name: fields.name.trim(),
              kind,
              url: fields.url.trim(),
              secret: fields.secret.trim(),
            })
            notice('已绑定通知渠道', 'success', `bind/${name}/${kind}`)
            close()
            void list.refetch()
          }}
        >
          <Field className="field">
            <FieldLabel htmlFor="channelName">渠道名称</FieldLabel>
            <ValidatedInput
              id="channelName"
              name="name"
              data-initial-focus
              required
              maxLength={40}
              autoComplete="off"
              placeholder="例如：生产环境审批群"
              issue="请填写渠道名称。"
            />
          </Field>
          <Field className="field">
            <FieldLabel htmlFor="channelKind">通知平台</FieldLabel>
            <Choice
              id="channelKind"
              value={kind}
              onChange={(value) => setKind(value as Channel['kind'])}
              options={Object.entries(kinds)}
            />
          </Field>
          <Field className="field">
            <FieldLabel htmlFor="channelUrl">Webhook 地址</FieldLabel>
            <ValidatedInput
              key={kind}
              id="channelUrl"
              name="url"
              type="password"
              autoComplete="off"
              spellCheck={false}
              required
              placeholder="粘贴机器人的 HTTPS 地址"
              issue="请填写 Webhook 地址。"
              aria-describedby="channelHint"
            />
            <small id="channelHint">仅支持 {kinds[kind]} 自定义机器人。绑定后不再显示地址和签名密钥。</small>
          </Field>
          <Field className="field">
            <FieldLabel htmlFor="channelSecret">签名密钥（可选）</FieldLabel>
            <Input
              key={kind}
              id="channelSecret"
              name="secret"
              type="password"
              autoComplete="off"
              spellCheck={false}
              placeholder="启用签名校验时填写"
            />
          </Field>
        </Modal>
      )}
      {action?.kind === 'remove' && (
        <Modal
          danger
          title="解绑通知渠道？"
          description={`${name} / ${action.channel.name}`}
          submit="确认解绑"
          onCancel={close}
          cancelLabel="取消"
          onSubmit={async () => {
            await api.json(`${url}/${encodeURIComponent(action.channel.id)}`, 'DELETE')
            notice('已解绑通知渠道', 'success', `unbind/${action.channel.id}`)
            close()
            await list.refetch()
            add.current?.focus()
          }}
        >
          <p>此渠道将不再接收新的审批通知。重新绑定时，需要再次提供 Webhook 地址和签名密钥。</p>
        </Modal>
      )}
    </section>
  )
}
