import { useRef, useState, type FormEvent } from 'react'
import { ArrowLeft, LoaderCircle } from 'lucide-react'
import { Diff } from '@/components/code'
import { EmptyState, PageHeading, PageTable } from '@/components/page'
import { Failure, Loading, More } from '@/components/shared'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Checkbox } from '@/components/ui/checkbox'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Choice } from '@/components/choice'
import { Separator } from '@/components/ui/separator'
import { TableCell, TableRow } from '@/components/ui/table'
import { useConsole, usePages, useRecord } from '@/console'
import { SensitiveContent } from '@/Sensitive'
import { actions, date, keyOf, revision, statuses, type Proposal, type Snapshot } from '@/lib/model'

function StatusBadge({ status }: Pick<Proposal, 'status'>) {
  return <Badge variant={status === 'pending' ? 'secondary' : 'outline'}>{statuses[status]}</Badge>
}

export function Approvals({ id }: { id?: string }) {
  const { space, review, publisher } = useConsole()
  const [mineOnly, setMineOnly] = useState(false)
  const [status, setStatus] = useState('pending')
  const list = usePages<Proposal>(
    `/v1/releases?namespace=${space!.id}&status=${status}${mineOnly ? '&mine=true' : ''}`,
    (p) => p.id,
    50,
  )
  if (id) return <Review key={id} id={id} />

  return (
    <section className="min-w-0 space-y-5 [overflow-wrap:anywhere]">
      <PageHeading
        title="变更审批"
        description={`${space!.name}（${space!.id}）的申请不能由申请人自行审批。`}
        actions={
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            {publisher && (
              <Label htmlFor="mineOnly" className="mr-2 min-h-9 cursor-pointer">
                <Checkbox
                  id="mineOnly"
                  checked={mineOnly}
                  onCheckedChange={(checked) => setMineOnly(checked === true)}
                />
                仅看指派给我
              </Label>
            )}
            <Label htmlFor="approvalStatus">申请状态</Label>
            <Choice
              id="approvalStatus"
              aria-label="申请状态"
              value={status}
              onChange={setStatus}
              options={[...Object.entries(statuses), ['', '全部申请']]}
            />
          </div>
        }
      />
      <div id="pendingList" className="min-w-0 space-y-4">
        {list.error ? (
          <Failure error={list.error} retry={list.refetch} />
        ) : list.isPending ? (
          <Loading />
        ) : !list.rows.length ? (
          <EmptyState
            title="没有匹配的申请"
            description={
              mineOnly
                ? '没有符合筛选条件的指派。取消「仅看指派给我」可查看空间内全部申请。'
                : status
                  ? '请选择其他申请状态，或查看全部申请。'
                  : '此空间尚未提交过变更申请。'
            }
          />
        ) : (
          <PageTable
            id="approvalTable"
            headers={['配置与变更说明', '变更类型', '申请人', '指定审批人', '申请时间', '状态', '操作']}
          >
            {list.rows.map((p) => (
              <TableRow key={p.id}>
                <TableCell className="min-w-48 max-w-sm whitespace-normal">
                  <div className="font-medium">
                    {p.group} / {p.dataId}
                  </div>
                  <p className="mt-1 text-sm text-muted-foreground">{p.request.note}</p>
                </TableCell>
                <TableCell>{actions[p.operation]}</TableCell>
                <TableCell className="max-w-40 whitespace-normal">{p.author}</TableCell>
                <TableCell className="max-w-40 whitespace-normal">{p.assignee || '未指定'}</TableCell>
                <TableCell>
                  <time className="tabular-nums" dateTime={p.submitted}>
                    {date(p.submitted)}
                  </time>
                </TableCell>
                <TableCell>
                  <StatusBadge status={p.status} />
                </TableCell>
                <TableCell className="text-right">
                  <Button
                    type="button"
                    size="sm"
                    variant="link"
                    data-proposal={p.id}
                    onClick={() => review(p.id)}
                  >
                    查看变更
                  </Button>
                </TableCell>
              </TableRow>
            ))}
          </PageTable>
        )}
        <More result={list} id="approvalMore">
          更多申请
        </More>
      </div>
    </section>
  )
}

function Review({ id }: { id: string }) {
  const { api, space, catalog, publisher, canEdit, done, review } = useConsole()
  const [decision, setDecision] = useState('approve')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const submitting = useRef(false)
  const reasonInput = useRef<HTMLInputElement>(null)
  const detail = useRecord<Proposal[]>(`/v1/releases?namespace=${space!.id}&id=${encodeURIComponent(id)}`)
  const p = detail.data?.[0]
  const req = p?.request
  const base = useRecord<Snapshot>(p && req?.expectedVersion ? revision(p, req.expectedVersion) : undefined)
  const target = useRecord<Snapshot>(p && req?.targetVersion ? revision(p, req.targetVersion) : undefined)
  const failed = [detail, base, target].find((query) => query.error)
  const heading = (
    <PageHeading
      title="申请详情"
      description={p ? keyOf(p) : id}
      actions={
        <Button type="button" variant="outline" data-close disabled={busy} onClick={() => review()}>
          <ArrowLeft />
          返回列表
        </Button>
      }
    />
  )
  if (!p || !req || failed || (req.expectedVersion && !base.data) || (req.targetVersion && !target.data)) {
    return (
      <section className="min-w-0 space-y-5 [overflow-wrap:anywhere]">
        {heading}
        {failed ? (
          <Failure error={failed.error!} retry={failed.refetch} />
        ) : detail.data && !p ? (
          <EmptyState title="未找到该申请" description="请返回列表，查看当前空间的变更申请。" />
        ) : (
          <Loading />
        )}
      </section>
    )
  }

  const pending = p.status === 'pending'
  const mine = p.author === catalog.principal.name
  const assignedElsewhere = !!p.assignee && p.assignee !== catalog.principal.name
  const decide = pending && !mine && publisher && !assignedElsewhere
  const withdraw = pending && mine && canEdit
  const deletion = p.operation === 'delete'
  const effective = deletion
    ? '删除配置'
    : p.operation === 'rollback'
      ? `重新发布 v${req.targetVersion}`
      : '发布配置'
  const approveLabel = deletion ? '同意并删除' : '同意并发布'
  const label = withdraw ? '撤回申请' : decision === 'reject' ? '确认驳回' : approveLabel
  const format = target.data?.format || req.format

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (submitting.current || (!decide && !withdraw)) return
    const op = withdraw ? 'withdraw' : decision
    const reason = reasonInput.current?.value.trim() ?? ''
    if (op === 'reject' && !reason) {
      setError('驳回时请填写原因。')
      reasonInput.current?.focus()
      return
    }
    submitting.current = true
    setBusy(true)
    setError('')
    let result: Proposal
    try {
      result = await api.json<Proposal>(`/v1/releases/${encodeURIComponent(id)}/${op}`, 'POST', { reason })
    } catch (err) {
      submitting.current = false
      setBusy(false)
      setError(err instanceof Error ? err.message : '操作失败，请重试。')
      return
    }
    done(
      `申请${statuses[result.status]}${result.published ? `，生效版本 v${result.published}` : ''}`,
      undefined,
      undefined,
      `decision/${id}`,
    )
    review()
  }

  return (
    <section className="min-w-0 space-y-5 [overflow-wrap:anywhere]">
      {heading}
      <Card className="min-w-0 bg-background">
        <CardHeader className="min-w-0 px-4 sm:px-6">
          <CardTitle className="flex flex-wrap items-center gap-3">
            {actions[p.operation]}申请
            <StatusBadge status={p.status} />
          </CardTitle>
          <CardDescription className="flex flex-wrap gap-x-6 gap-y-1">
            <span>申请人：{p.author}</span>
            <span>指定审批人：{p.assignee || '未指定'}</span>
            <span>
              申请时间：<time dateTime={p.submitted}>{date(p.submitted)}</time>
            </span>
          </CardDescription>
          <p className="mt-2 whitespace-pre-wrap">变更说明：{req.note}</p>
        </CardHeader>
        <Separator />
        <CardContent className="min-w-0 space-y-3 px-4 sm:px-6">
          <h2 className="text-base font-semibold">版本对比</h2>
          {p.sensitive || base.data?.sensitive || target.data?.sensitive ? (
            <>
              {!!req.expectedVersion && !base.data?.deleted && (
                <SensitiveContent
                  item={p}
                  target={{ version: req.expectedVersion }}
                  label={`基准 v${req.expectedVersion}`}
                />
              )}
              {!!req.targetVersion && (
                <SensitiveContent
                  item={p}
                  target={{ version: req.targetVersion }}
                  label={`目标 v${req.targetVersion}`}
                />
              )}
              {p.operation === 'publish' && (
                <SensitiveContent item={p} target={{ proposalId: p.id }} label="申请内容" />
              )}
            </>
          ) : (
            <Diff
              before={base.data?.content ?? ''}
              after={target.data?.content ?? req.content ?? ''}
              from={base.data ? `基准 v${req.expectedVersion}（${base.data.format}）` : '新建前'}
              to={deletion ? '删除后' : `申请内容${format ? `（${format}）` : ''}`}
            />
          )}
        </CardContent>
        <Separator />
        <CardFooter className="min-w-0 flex-col items-stretch gap-3 px-4 sm:px-6">
          {!pending ? (
            <>
              <div className="flex flex-wrap gap-x-6 gap-y-1">
                {p.reviewer && <span>操作人：{p.reviewer}</span>}
                {p.decided && (
                  <span>
                    操作时间：<time dateTime={p.decided}>{date(p.decided)}</time>
                  </span>
                )}
                {!!p.published && <span>生效版本：v{p.published}</span>}
              </div>
              {p.reason && <p className="whitespace-pre-wrap">审批说明：{p.reason}</p>}
            </>
          ) : (
            <>
              <p>
                通过审批后将立即{effective}。{deletion && '订阅者将收到删除通知。'}
              </p>
              {mine && (
                <p className="text-muted-foreground">不能审批自己的申请。若要修改，请先撤回再重新提交。</p>
              )}
              {assignedElsewhere && !mine && (
                <p className="text-muted-foreground">此申请已指派给 {p.assignee}，其他账号不能代为审批。</p>
              )}
              {(decide || withdraw) && (
                <form onSubmit={submit} autoComplete="off" aria-busy={busy} className="min-w-0 space-y-4">
                  {decide && (
                    <div className="grid gap-4 sm:grid-cols-[auto_minmax(0,1fr)]">
                      <div className="grid min-w-0 gap-2">
                        <Label htmlFor="approvalDecision">审批结果</Label>
                        <Choice
                          id="approvalDecision"
                          disabled={busy}
                          value={decision}
                          onChange={(value) => {
                            setDecision(value)
                            setError('')
                          }}
                          options={[
                            ['approve', approveLabel],
                            ['reject', '驳回'],
                          ]}
                        />
                      </div>
                      <div className="grid min-w-0 gap-2">
                        <Label htmlFor="approvalReason">审批说明</Label>
                        <Input
                          ref={reasonInput}
                          id="approvalReason"
                          name="reason"
                          placeholder="驳回时必填"
                          maxLength={200}
                          aria-invalid={!!error && decision === 'reject'}
                          aria-describedby={error ? 'approvalError' : undefined}
                          aria-required={decision === 'reject'}
                          disabled={busy}
                          onChange={() => setError('')}
                        />
                      </div>
                    </div>
                  )}
                  {error && (
                    <Alert id="approvalError" variant="destructive">
                      <AlertDescription>{error}</AlertDescription>
                    </Alert>
                  )}
                  <div className="flex justify-end">
                    <Button type="submit" disabled={busy}>
                      {busy && <LoaderCircle className="motion-safe:animate-spin" />}
                      {label}
                    </Button>
                  </div>
                </form>
              )}
            </>
          )}
        </CardFooter>
      </Card>
    </section>
  )
}
