import { Protection, SensitiveContent } from '@/Sensitive'
import { InfoNote } from '@/components/info-note'
import { Card, CardContent } from '@/components/ui/card'
import { PageHeading } from '@/components/page'
import {
  ArrowLeft,
  Clock3,
  Code2,
  CopyPlus,
  Folder,
  History,
  Link2,
  PencilLine,
  Radio,
  Trash2,
  UserRound,
} from 'lucide-react'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { CopyButton, Failure, FileIcon, Loading, More } from '@/components/shared'
import { Code, Diff } from '@/components/code'
import { useConsole, usePages, useRecord, views, type Tab } from '@/console'
import { actions, date, path, revision, type Current, type Meta, type Snapshot } from '@/lib/model'

export function Detail({ meta }: { meta: Meta }) {
  const { view, canEdit, back, tab, setTab, open } = useConsole()
  const status = useRecord<Current>(`${path(meta)}/gray`)
  const current = status.data?.current
  const audit = view === 'audit'
  const m = audit || !current ? meta : current
  const deleted = m.deleted && !audit
  const editable = !audit && canEdit && !!current && !deleted && !status.error
  const gray = !!status.data?.gray
  return (
    <article id="detail" aria-label="配置详情">
      <Button variant="link" size="sm" data-do="back" className="back" onClick={back}>
        <ArrowLeft />
        返回{views[view]}
      </Button>
      <div className="bar">
        <div className="flex min-w-0 items-center gap-3">
          <FileIcon format={m.format} />
          <h1>{m.dataId}</h1>
          <Badge variant="secondary" className="chip">
            v{m.version}
          </Badge>
        </div>
        {!audit && current && <Protection meta={current} />}
        {editable && (
          <div className="toolbar">
            {!m.sensitive && (
              <Button variant="outline" data-do="clone" onClick={() => open({ kind: 'clone', meta: m })}>
                <CopyPlus />
                克隆
              </Button>
            )}
            {!gray && (
              <Button
                variant="outline"
                data-do="delete"
                aria-label="移入回收站"
                title="移入回收站"
                size="icon"
                className="hover:text-destructive"
                onClick={() => open({ kind: 'delete', meta: m })}
              >
                <Trash2 />
              </Button>
            )}
            {gray ? (
              <Button onClick={() => setTab('gray')}>
                <Radio />
                管理灰度
              </Button>
            ) : (
              <Button data-do="edit" onClick={() => open({ kind: 'edit', meta: m })}>
                <PencilLine />
                {m.sensitive ? '替换内容' : '编辑配置'}
              </Button>
            )}
          </div>
        )}
      </div>
      <div className="meta">
        <span>
          <Folder />
          {m.group}
        </span>
        <span>
          <Clock3 />
          {date(m.updated)}
        </span>
        <span>
          <UserRound />
          {m.author}
        </span>
      </div>
      {status.error && <Failure error={status.error} retry={status.refetch} />}
      {!audit && current && current.deleted !== meta.deleted && (
        <InfoNote className="mb-4">
          配置已被其他成员{current.deleted ? '删除' : '恢复'}，下方显示最新版本。
        </InfoNote>
      )}
      <Card className="min-w-0 gap-0 py-0 shadow-none">
        <Tabs
          className="detail-panel"
          value={deleted ? 'history' : tab}
          onValueChange={(value) => setTab(value as Tab)}
        >
          <TabsList className="tabs" variant="line" aria-label="配置详情选项">
            {!deleted && (
              <TabsTrigger value="body" data-tab="body">
                <Code2 />
                配置内容
              </TabsTrigger>
            )}
            {!audit && (
              <TabsTrigger value="history" data-tab="history">
                <History />
                {deleted ? '恢复配置' : '历史版本'}
              </TabsTrigger>
            )}
            {!audit && !deleted && (
              <TabsTrigger value="gray" data-tab="gray">
                <Radio />
                灰度<span className="tab-extension">与监听</span>
                {gray && <span className="dot" aria-label="灰度中" />}
              </TabsTrigger>
            )}
            {!deleted && (
              <TabsTrigger value="access" data-tab="access">
                <Link2 />
                接入方式
              </TabsTrigger>
            )}
          </TabsList>
          <TabsContent value="body">
            {m.deleted ? (
              <InfoNote>此版本是删除记录。如需恢复配置，请前往回收站选择删除前的版本。</InfoNote>
            ) : (
              <Body meta={m} current={audit ? current : undefined} />
            )}
          </TabsContent>
          <TabsContent value="history">
            <Versions key={m.version} meta={m} />
          </TabsContent>
          <TabsContent value="gray">
            {status.data ? <GrayPanel meta={m} status={status.data} /> : !status.error && <Loading />}
          </TabsContent>
          <TabsContent value="access">
            <Guide meta={m} />
          </TabsContent>
        </Tabs>
      </Card>
    </article>
  )
}

function Body({ meta: m, current }: { meta: Meta; current?: Meta | null }) {
  const { view, open, canEdit } = useConsole()
  const { data, error, refetch } = useRecord<Snapshot>(revision(m, m.version))
  if (error) return <Failure error={error} retry={refetch} />
  if (!data) return <Loading />
  if (data.sensitive || m.sensitive || current?.sensitive)
    return <SensitiveContent item={m} label={`版本 v${m.version}`} target={{ version: m.version }} />
  return (
    <div className="space-y-4">
      <div className="lineup">
        <div className="flex flex-wrap items-center gap-2.5">
          <Badge variant="secondary">{m.format.toUpperCase()}</Badge>
          <span className="help">{m.size} B</span>
          <span>{view === 'audit' ? `${actions[m.action]}快照` : '已发布'}</span>
        </div>
        <div className="toolbar">
          {current && current.version > m.version && (
            <Button
              size="sm"
              data-audit-rollback
              onClick={() => open({ kind: 'compare', meta: current, target: m.version })}
            >
              {!canEdit ? '查看差异' : current.deleted ? '预览并恢复' : '对比与回滚'}
            </Button>
          )}
          <CopyButton value={data.content} label="复制内容" />
        </div>
      </div>
      {m.note && <p className="help">变更说明：{m.note}</p>}
      <Code text={data.content} format={m.format} />
      <div className="help text-xs">
        SHA-256　<code>{m.hash}</code>
      </div>
    </div>
  )
}

function Versions({ meta }: { meta: Meta }) {
  const { open, canEdit } = useConsole()
  const result = usePages<Meta>(`${path(meta)}/history`, (row) => row.version)
  if (result.error) return <Failure error={result.error} retry={result.refetch} />
  if (result.isPending) return <Loading />
  return (
    <div id="versions">
      {meta.deleted && (
        <InfoNote>
          配置已删除。
          {canEdit ? '选择一个历史版本恢复，之前的变更记录会保留。' : '可查看删除前的历史内容。'}
        </InfoNote>
      )}
      {result.rows.map((v) => (
        <div className="item" key={v.version}>
          <div className="min-w-0 grow">
            <div className="flex flex-wrap items-center gap-2">
              <Badge variant="secondary">v{v.version}</Badge>
              <strong>
                {actions[v.action]}
                {v.from ? `自 v${v.from}` : ''}
              </strong>
            </div>
            <p>{v.note}</p>
            <small>
              {v.author}　{date(v.updated)}　{v.format.toUpperCase()}
            </small>
          </div>
          {v.sensitive && !v.deleted && (
            <SensitiveContent item={v} target={{ version: v.version }} label={`历史 v${v.version}`} />
          )}
          {meta.version === v.version ? (
            <Badge variant="outline">当前版本</Badge>
          ) : (
            !v.deleted &&
            v.version < meta.version && (
              <Button
                size="sm"
                variant="outline"
                data-compare={v.version}
                onClick={() => open({ kind: 'compare', meta, target: v.version })}
              >
                {!canEdit ? '查看差异' : meta.deleted ? '预览并恢复' : '对比与回滚'}
              </Button>
            )
          )}
        </div>
      ))}
      <More result={result}>加载更早版本</More>
    </div>
  )
}

function GrayPanel({ meta, status }: { meta: Meta; status: Current }) {
  const { publisher, space, open } = useConsole()
  const { gray, listeners } = status
  const base = useRecord<Snapshot>(gray ? revision(meta, meta.version) : undefined)
  if (!status.current || status.current.deleted) return <InfoNote>配置已不存在，请刷新列表。</InfoNote>
  return (
    <div className="space-y-5">
      <div className="lineup">
        <h2>{gray ? '灰度发布中' : '未启用灰度'}</h2>
        <span className="flex items-center gap-2 text-muted-foreground">
          <Radio className="size-4" />
          当前订阅数 {listeners}
        </span>
      </div>
      <p className="help">
        客户端通过 <code>X-Vela-Instance</code> 传入实例 ID。指定名单或哈希分桶任一命中即读取灰度内容；未传 ID
        的请求仍读取正式版本。
      </p>
      {space?.requireApproval && <InfoNote>当前空间已启用双人审批，不能直接灰度发布。</InfoNote>}
      {publisher && !space?.requireApproval && (
        <div className="toolbar">
          <Button id="setGray" onClick={() => open({ kind: 'gray', meta, gray })}>
            {gray ? '调整灰度' : '新建灰度'}
          </Button>
          {gray && (
            <>
              <Button id="promoteGray" variant="outline" onClick={() => open({ kind: 'promote', meta, gray })}>
                转为全量
              </Button>
              <Button
                id="cancelGray"
                variant="outline"
                className="text-destructive"
                onClick={() => open({ kind: 'cancel', meta, gray })}
              >
                撤销灰度
              </Button>
            </>
          )}
        </div>
      )}
      {gray && (
        <>
          <InfoNote className="space-y-1">
            <p>
              分桶比例 {gray.percent}%　指定实例：{gray.instances?.join('、') || '无'}
            </p>
            <p>{gray.candidate.note}</p>
            <p>
              {gray.candidate.author}　{date(gray.candidate.updated)}
            </p>
          </InfoNote>
          {gray.candidate.sensitive || base.data?.sensitive ? (
            <SensitiveContent item={meta} target={{ grayRevision: gray.revision }} label="灰度版本" />
          ) : base.error ? (
            <Failure error={base.error} retry={base.refetch} />
          ) : base.data ? (
            <Diff
              before={base.data.content}
              after={gray.candidate.content}
              from={`正式版本 v${meta.version}`}
              to="灰度版本"
            />
          ) : (
            <Loading />
          )}
        </>
      )}
    </div>
  )
}

export function GuidePage() {
  return (
    <>
      <PageHeading title="接入指南" description="使用只读应用令牌读取当前空间的配置并订阅变更。" />
      <Card className="min-w-0 shadow-none">
        <CardContent>
          <Guide />
        </CardContent>
      </Card>
    </>
  )
}
function Guide({ meta }: { meta?: Meta }) {
  const { space } = useConsole()
  const namespace = meta?.namespace ?? space?.id ?? '{namespace}'
  const url = location.origin + (meta ? path(meta) : `/v1/configs/${namespace}/{group}/{dataId}`)
  const spring = [
    'spring.cloud.nacos.config.server-addr=${NACOS_ADDR}',
    `spring.cloud.nacos.config.namespace=${namespace}`,
    'spring.cloud.nacos.config.username=${NACOS_USERNAME}',
    'spring.cloud.nacos.config.password=${NACOS_PASSWORD}',
    `spring.config.import=nacos:${meta?.dataId ?? '{dataId}'}?group=${meta?.group ?? '{group}'}&refreshEnabled=true`,
  ].join('\n')
  return (
    <div className="space-y-5">
      <p className="help">
        使用请求头 <code>Authorization: Bearer &lt;应用令牌&gt;</code>；请勿将个人账号或控制台会话用于应用接入。
        {!meta && '请将路径中的占位符替换为实际分组和 Data ID。'}
      </p>
      {['读取当前配置', '订阅变更（SSE）'].map((label, i) => {
        const endpoint = url + (i ? '/watch' : '')
        return (
          <section key={label}>
            <div className="lineup mb-2">
              <strong>{label}</strong>
              <CopyButton value={endpoint} label="复制地址" />
            </div>
            <pre className="sample">GET {endpoint}</pre>
          </section>
        )
      })}
      <p className="help">
        订阅建立后会收到当前版本，后续变更需重新读取。将上次响应的 ETag 传入 If-None-Match，304
        表示内容未变，404 表示不存在或已删除。参与灰度时，读取与订阅请求应使用相同的 X-Vela-Instance。
      </p>
      <section className="space-y-2 border-t pt-4">
        <div className="lineup">
          <strong>Nacos 配置 SDK</strong>
          <CopyButton value={spring} label="复制 Spring 配置" />
        </div>
        <p className="help">
          请先向管理员确认已启用 Nacos 入口。将 SDK 地址、应用令牌名称和令牌值分别注入下方三个环境变量。
          使用 gRPC 时还需连通 SDK 端口加 1000 对应的端口。此入口只读取正式版本。
        </p>
        <pre className="sample" data-nacos-guide="" aria-label="Spring Cloud Alibaba 接入示例">{spring}</pre>
        <p className="help">
          Spring Cloud Alibaba 2023.0.3.4 示例适用于 properties 等 Spring 可解析的配置。
          {!meta && '使用前请替换 {dataId} 和 {group}，也可以在配置详情的「接入方式」复制已填好的示例。'}
        </p>
      </section>
    </div>
  )
}
