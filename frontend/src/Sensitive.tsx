import { useCallback, useEffect, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { LockKeyhole } from 'lucide-react'
import { useConsole } from '@/console'
import { keyOf, path, validID, type Key, type Meta } from '@/lib/model'
import { Modal } from '@/components/shared'
import { InfoNote } from '@/components/info-note'
import { Choice } from '@/components/choice'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'

export function Protection({ meta }: { meta?: Meta }) {
  const { admin, api, space, notice, back } = useConsole()
  const [editing, setEditing] = useState(false)
  const [undo, setUndo] = useState(false)
  const remove = meta ? !!meta.sensitive : undo
  const client = useQueryClient()
  if (!admin || !space) return null
  const title = !meta ? '预先保护' : meta.sensitive ? '解除敏感保护' : '设为敏感'
  return (
    <>
      <Button
        id="protectKey"
        variant="outline"
        onClick={() => {
          setUndo(false)
          setEditing(true)
        }}
      >
        <LockKeyhole />
        {title}
      </Button>
      {editing && (
        <Modal
          title={title}
          description={meta ? keyOf(meta) : `空间 ${space.id} · 尚未创建的配置`}
          onCancel={() => setEditing(false)}
          cancelLabel="取消"
          submit={undo ? '确认撤销预保护' : '确认设置'}
          danger={!!meta?.sensitive}
          onSubmit={async ({ group, dataId, confirm }) => {
            const key = meta ?? { namespace: space.id, group: group.trim(), dataId: dataId.trim() }
            if (!validID.test(key.dataId) || !validID.test(key.group))
              throw new Error('请检查分组和 Data ID。')
            if (confirm !== keyOf(key)) throw new Error('请输入完全相同的配置键。')
            await api.json(`${path(key)}/sensitivity`, 'POST', {
              sensitive: !remove,
              expectedVersion: meta?.version ?? 0,
              confirm,
            })
            setEditing(false)
            if (meta) back()
            await client.invalidateQueries()
            notice(remove ? '已解除敏感保护' : `已保护 ${key.dataId}`)
          }}
        >
          {!meta && (
            <Choice
              id="protectionMode"
              aria-label="预保护操作"
              value={undo ? 'remove' : 'add'}
              options={[
                ['add', '设置预保护'],
                ['remove', '撤销预保护'],
              ]}
              onChange={(value) => setUndo(value === 'remove')}
            />
          )}
          <InfoNote>
            {undo
              ? '仅撤销未发布键的保护。撤销后首次发布的内容将按普通配置处理。'
              : meta?.sensitive
                ? '解除后，拥有空间读取权限的用户将能查看、复制和导出此键的内容，包括历史正文。'
                : '保护覆盖历史、灰度与审批。仅总管理员和本空间审批管理员可凭本人密码单次查看。已授权应用读取不变。'}
          </InfoNote>
          {!meta && (
            <>
              {!undo && (
                <p className="help">先保护配置键，再通过「新建配置」发布，避免首次发布时暴露正文。</p>
              )}
              <Label htmlFor="protectGroup">分组</Label>
              <Input id="protectGroup" name="group" defaultValue="DEFAULT_GROUP" required />
              <Label htmlFor="protectDataId">Data ID</Label>
              <Input id="protectDataId" name="dataId" required />
            </>
          )}
          <Label htmlFor="protectConfirm">输入完整配置键确认（空间/分组/Data ID）</Label>
          <Input
            id="protectConfirm"
            name="confirm"
            required
            autoComplete="off"
            placeholder={meta ? keyOf(meta) : `${space.id}/DEFAULT_GROUP/example.yaml`}
          />
        </Modal>
      )}
    </>
  )
}

type Target = { version: number } | { proposalId: string } | { grayRevision: number }

// Cleartext lives only in this dialog, never in a query cache or clipboard helper.
export function SensitiveContent({ item, target, label }: { item: Key; target: Target; label: string }) {
  const { publisher } = useConsole()
  const [show, setShow] = useState(false)
  const close = useCallback(() => setShow(false), [])
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-3 rounded-md border border-dashed bg-muted p-3 text-sm">
      <LockKeyhole aria-hidden="true" className="size-4 text-primary" />
      <span className="grow">{label} · 敏感正文已隐藏</span>
      {publisher && (
        <Button type="button" size="sm" data-reveal variant="outline" onClick={() => setShow(true)}>
          验证后查看
        </Button>
      )}
      {show && (
        <RevealDialog
          key={keyOf(item) + JSON.stringify(target)}
          item={item}
          target={target}
          label={label}
          close={close}
        />
      )}
    </div>
  )
}

function RevealDialog({
  item,
  target,
  label,
  close,
}: {
  item: Key
  target: Target
  label: string
  close: () => void
}) {
  const { api } = useConsole()
  const [body, setBody] = useState<string>()
  useEffect(() => {
    if (body === undefined) return
    const timer = window.setTimeout(close, 30_000)
    const hide = () => {
      if (document.hidden) close()
    }
    document.addEventListener('visibilitychange', hide)
    return () => {
      window.clearTimeout(timer)
      document.removeEventListener('visibilitychange', hide)
    }
  }, [body, close])
  return body === undefined ? (
    <Modal
      key="confirm"
      title="确认查看敏感配置"
      description={`${keyOf(item)} · ${label}`}
      submit="确认查看"
      onCancel={close}
      cancelLabel="取消"
      onSubmit={async ({ currentPassword }) => {
        const result = await api.json<{ content: string }>(`${path(item)}/reveal`, 'POST', {
          ...target,
          currentPassword,
        })
        if (document.hidden) close()
        else setBody(result.content)
      }}
    >
      <p>本次查看将记录到安全审计。请确认周围环境安全，正文将在 30 秒后或切换标签页时自动隐藏。</p>
      <Label htmlFor="revealPassword">当前密码</Label>
      <Input
        id="revealPassword"
        name="currentPassword"
        type="password"
        autoComplete="current-password"
        required
        data-initial-focus
      />
    </Modal>
  ) : (
    <Modal
      key="revealed"
      title={label}
      description={keyOf(item)}
      onCancel={close}
      cancelLabel="立即隐藏"
      wide
    >
      <pre
        data-revealed
        className="max-h-[50vh] overflow-auto rounded-md bg-muted p-4 text-sm wrap-anywhere whitespace-pre-wrap"
      >
        {body}
      </pre>
      <p className="help">本次查看已记录，30 秒后自动隐藏。</p>
    </Modal>
  )
}
