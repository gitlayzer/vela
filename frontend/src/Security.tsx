import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { History, MonitorCheck, ShieldCheck } from 'lucide-react'
import { useConsole } from '@/console'
import { date, type Event } from '@/lib/model'
import { Choice } from '@/components/choice'
import { EmptyState, PageHeading, PageTable } from '@/components/page'
import { Failure, Loading, Modal } from '@/components/shared'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { TableCell, TableRow } from '@/components/ui/table'

const outcomes = { success: '登录成功', failure: '验证失败', locked: '账号锁定' }
const receipts = {
  pending: '待发送',
  sending: '发送中',
  sent: '已送达',
  failed: '投递失败',
  cancelled: '已取消',
}
type Device = {
  id: string
  account: string
  source: string
  device: string
  current: boolean
  createdAt: string
  lastActive: string
  expiresAt: string
}
type Login = Pick<Device, 'id' | 'account' | 'device' | 'source'> & {
  at: string
  result: keyof typeof outcomes
  alerts: (keyof typeof receipts)[]
}
type Page<T> = { items: T[]; more: boolean }
type Section = 'devices' | 'logins' | 'audit'

export default function Security() {
  const {
    api,
    admin,
    catalog: { principal },
    notice,
    navigate,
  } = useConsole()
  const auditor = principal.role === 'auditor'
  const [section, setSection] = useState<Section>('logins')
  const [all, setAll] = useState(admin || auditor)
  const [result, setResult] = useState('')
  const [account, setAccount] = useState('')
  const [page, setPage] = useState(0)
  const [end, setEnd] = useState<{ account: string; device?: Device }>()
  const canListAll = admin || (auditor && section !== 'devices')
  const params = new URLSearchParams({ offset: String(page * 25) })
  if (all && canListAll) {
    params.set('scope', 'all')
    if (account) params.set('account', account)
  }
  if (section === 'logins' && result) params.set('result', result)
  const url = `/v1/security/${section}?${params}`
  const records = useQuery({
    queryKey: [url],
    queryFn: ({ signal }) => api.json<Page<Login | Device | Event>>(url, 'GET', undefined, signal),
  })
  const rows = records.data?.items ?? []
  const owner = all && canListAll ? account : principal.name
  return (
    <section className="min-w-0 space-y-5">
      <PageHeading
        title="账号安全"
        description={
          section === 'devices'
            ? '仅显示仍有效的会话。最近活动按分钟更新，当前设备请从右上角退出。'
            : section === 'audit'
              ? '记录用户权限、会话管理和敏感配置操作，不包含配置正文。'
              : '保留最近 30 天、至多 5,000 条登录和身份确认记录。来源为直连地址，代理部署显示代理地址。'
        }
        actions={
          admin &&
          section === 'logins' && (
            <Button variant="outline" onClick={() => navigate('account')}>
              配置锁定告警
            </Button>
          )
        }
      />
      <Tabs
        value={section}
        onValueChange={(s) => {
          setSection(s as Section)
          setPage(0)
          setAccount('')
        }}
      >
        <TabsList variant="line" aria-label="账号安全视图" className="max-w-full">
          <TabsTrigger value="logins" data-security="logins">
            <History className="hidden sm:block" />
            登录记录
          </TabsTrigger>
          <TabsTrigger value="devices" data-security="devices">
            <MonitorCheck className="hidden sm:block" />
            在线设备
          </TabsTrigger>
          {(admin || auditor) && (
            <TabsTrigger value="audit" data-security="audit">
              <ShieldCheck className="hidden sm:block" />
              安全审计
            </TabsTrigger>
          )}
        </TabsList>
      </Tabs>
      <div className="lineup">
        <div className="toolbar">
          {canListAll && (
            <Choice
              id="securityScope"
              aria-label="查看范围"
              value={all ? 'all' : 'self'}
              options={[
                ['self', '仅本人'],
                ['all', '全部账号'],
              ]}
              onChange={(v) => {
                setAll(v === 'all')
                setPage(0)
                setAccount('')
              }}
            />
          )}
          {section === 'logins' && (
            <Choice
              id="securityResult"
              aria-label="验证结果"
              value={result}
              options={[['', '全部结果'], ...Object.entries(outcomes)]}
              onChange={(v) => {
                setResult(v)
                setPage(0)
              }}
            />
          )}
          {canListAll && all && (
            <form
              key={section}
              className="flex min-w-0 flex-wrap gap-2"
              onSubmit={(e) => {
                e.preventDefault()
                setAccount(String(new FormData(e.currentTarget).get('account')).trim())
                setPage(0)
              }}
            >
              <Input
                name="account"
                type="search"
                aria-label="按账号筛选"
                maxLength={48}
                className="w-44 max-w-full bg-background"
                placeholder="输入完整账号"
              />
              <Button type="submit" variant="outline">
                筛选
              </Button>
            </form>
          )}
        </div>
        {section === 'devices' && owner && (
          <Button
            id="endOthers"
            variant="outline"
            disabled={!rows.some((r) => 'current' in r && !r.current)}
            onClick={() => setEnd({ account: owner })}
          >
            {owner === principal.name ? '结束其余设备' : '结束该账号全部会话'}
          </Button>
        )}
      </div>
      {records.error ? (
        <Failure error={records.error} retry={records.refetch} />
      ) : records.isPending ? (
        <Loading />
      ) : !rows.length ? (
        <EmptyState title="没有匹配的记录" description="调整筛选条件或刷新数据后再试。" />
      ) : section === 'devices' ? (
        <PageTable
          id="devicesTable"
          headers={['设备 / 账号', '来源地址', '创建时间', '最近活动', '到期时间', '操作']}
        >
          {(rows as Device[]).map((d) => (
            <TableRow key={d.id} className={d.current ? 'bg-secondary/60' : ''}>
              <TableCell className="whitespace-normal wrap-anywhere">
                <strong>{d.device}</strong>
                <small className="block">{d.account}</small>
              </TableCell>
              <TableCell className="max-w-44 whitespace-normal wrap-anywhere">
                {d.source || '未记录'}
              </TableCell>
              {[d.createdAt, d.lastActive, d.expiresAt].map((stamp, i) => (
                <TableCell key={i} className="whitespace-normal tabular-nums">
                  <time dateTime={stamp}>{date(stamp)}</time>
                </TableCell>
              ))}
              <TableCell>
                {d.current ? (
                  <Badge variant="secondary">当前设备</Badge>
                ) : (
                  <Button
                    size="sm"
                    variant="outline"
                    data-end-device
                    onClick={() => setEnd({ account: d.account, device: d })}
                  >
                    下线
                  </Button>
                )}
              </TableCell>
            </TableRow>
          ))}
        </PageTable>
      ) : section === 'audit' ? (
        <PageTable id="securityAudit" headers={['操作', '操作人', '对象', '时间']}>
          {(rows as Event[]).map((e) => (
            <TableRow key={e.id}>
              <TableCell>{e.action}</TableCell>
              <TableCell>{e.actor}</TableCell>
              <TableCell className="whitespace-normal wrap-anywhere">{e.detail}</TableCell>
              <TableCell>{date(e.updated)}</TableCell>
            </TableRow>
          ))}
        </PageTable>
      ) : (
        <PageTable
          id="loginsTable"
          headers={['账号', '时间', '来源地址', '设备 / 入口', '验证结果', '锁定告警']}
        >
          {(rows as Login[]).map((r) => (
            <TableRow key={r.id}>
              <TableCell className="whitespace-normal wrap-anywhere font-medium">
                {r.account || '未知账号'}
              </TableCell>
              <TableCell className="tabular-nums">{date(r.at)}</TableCell>
              <TableCell className="max-w-44 whitespace-normal wrap-anywhere">
                {r.source || '未记录'}
              </TableCell>
              <TableCell>{r.device}</TableCell>
              <TableCell>
                <Badge
                  variant={
                    r.result === 'locked' ? 'destructive' : r.result === 'success' ? 'secondary' : 'outline'
                  }
                >
                  {outcomes[r.result]}
                </Badge>
              </TableCell>
              <TableCell className="max-w-48 whitespace-normal">
                {r.alerts.map((s) => receipts[s]).join('、') || (r.result === 'locked' ? '未配置渠道' : '—')}
              </TableCell>
            </TableRow>
          ))}
        </PageTable>
      )}
      <div className="toolbar justify-end">
        <Button variant="outline" size="sm" disabled={!page} onClick={() => setPage(page - 1)}>
          上一页
        </Button>
        <span className="help">第 {page + 1} 页</span>
        <Button variant="outline" size="sm" disabled={!records.data?.more} onClick={() => setPage(page + 1)}>
          下一页
        </Button>
      </div>
      {end && (
        <Modal
          title="确认结束会话？"
          description={`${end.account} · ${end.device ? `${end.device.device} / ${end.device.source || '未记录地址'}` : end.account === principal.name ? '当前设备以外的全部会话' : '全部会话'}`}
          danger
          submit="确认下线"
          cancelLabel="取消"
          onCancel={() => setEnd(undefined)}
          onSubmit={async () => {
            const { ended } = await api.json<{ ended: number }>('/v1/security/revoke', 'POST', {
              account: end.account,
              id: end.device?.id,
              others: !end.device,
              confirm: true,
            })
            notice(`已结束 ${ended} 个会话`, 'success')
            setEnd(undefined)
            setPage(0)
            void records.refetch()
          }}
        >
          <p>选中的设备将无法继续使用原会话，需要重新登录。此操作会记入安全审计。</p>
        </Modal>
      )}
    </section>
  )
}
