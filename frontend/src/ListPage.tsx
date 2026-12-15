import { Protection } from '@/Sensitive'
import { PageHeading, EmptyState } from '@/components/page'
import { Kbd } from '@/components/ui/kbd'
import { Card } from '@/components/ui/card'
import type { ListView } from '@/console'
import { useEffect, useRef, useState, type Dispatch, type SetStateAction } from 'react'
import { flexRender, getCoreRowModel, useReactTable, type ColumnDef } from '@tanstack/react-table'
import {
  ArrowDownWideNarrow,
  ArrowLeftRight,
  ChevronLeft,
  ChevronRight,
  CircleCheck,
  CopyPlus,
  Ellipsis,
  FilePlus2,
  Files,
  History,
  ListFilter,
  Plus,
  Radio,
  RotateCcw,
  Search,
  SearchX,
  ShieldCheck,
  Trash2,
} from 'lucide-react'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'
import { Choice } from '@/components/choice'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Failure, FileIcon, Loading } from '@/components/shared'
import { initialFilters, useConsole, useRecord, views, type Filters } from '@/console'
import { actions, date, keyOf, type List, type Meta } from '@/lib/model'

const descriptions = {
  configs: '管理当前命名空间的配置，查看版本与发布状态。',
  audit: '按发布时间倒序查看历史快照，可与当前版本对比。',
  trash: '已删除的配置不再对外提供，可选择历史版本恢复。',
}

type ListProps = { view: ListView; filters: Filters; setFilters: Dispatch<SetStateAction<Filters>> }
export default function ListPage({ view, filters, setFilters }: ListProps) {
  const { space, canEdit, publisher, open } = useConsole()
  const mayImport = publisher && !space?.requireApproval
  const { q, group, page, size, before } = filters
  const audit = view === 'audit'
  const configs = view === 'configs'
  const [term, setTerm] = useState(q)
  const [composing, setComposing] = useState(false)
  const search = useRef<HTMLInputElement>(null)
  useEffect(() => {
    if (composing) return
    const timer = window.setTimeout(() => setTerm(q), 220)
    return () => window.clearTimeout(timer)
  }, [q, composing])
  useEffect(() => {
    function focusSearch(event: KeyboardEvent) {
      if (
        event.key === '/' &&
        !event.defaultPrevented &&
        !event.isComposing &&
        !event.metaKey &&
        !event.ctrlKey &&
        !event.altKey &&
        !document.querySelector('[role=dialog],[role=alertdialog],[role=menu],[role=listbox]') &&
        !(
          event.target instanceof HTMLElement &&
          (event.target.isContentEditable || event.target.closest('input,textarea,select,[role=combobox]'))
        )
      ) {
        event.preventDefault()
        search.current?.focus()
      }
    }
    document.addEventListener('keydown', focusSearch)
    return () => document.removeEventListener('keydown', focusSearch)
  }, [])
  const params = new URLSearchParams({ namespace: space!.id, group, q: term.trim() })
  if (audit) {
    if (before.length) params.set('before', String(before.at(-1)))
  } else {
    params.set('deleted', String(!configs))
    params.set('content', String(configs))
    params.set('limit', String(size))
    params.set('offset', String(size * (page - 1)))
  }
  const query = useRecord<List | Meta[]>(`/v1/${audit ? 'audit' : 'configs'}?${params}`)
  const data = query.data
  const rows = Array.isArray(data) ? data : (data?.items ?? [])
  const total = Array.isArray(data) ? data.length : data?.total
  const gray = new Set(Array.isArray(data) ? [] : data?.grayKeys)
  const pages = Math.max(1, Math.ceil((total ?? 0) / size))
  const [groupList, setGroupList] = useState<string[]>([])
  useEffect(() => {
    if (!data) return
    if (Array.isArray(data))
      setGroupList((prev) => Array.from(new Set([...prev, ...data.map((r) => r.group)])).sort())
    else setGroupList([...(data.groups ?? [])].sort())
    if (!audit && page > pages && term === q) setFilters((old) => ({ ...old, page: pages }))
  }, [data, audit, pages, page, q, term, setFilters])
  const groups = group && !groupList.includes(group) ? [group, ...groupList] : groupList
  const filtered = !!(q || group)
  const loading = query.isPending || q !== term || (!audit && total !== undefined && page > pages)
  function filter(next: Partial<Filters>) {
    setFilters({ ...filters, page: 1, before: [], ...next })
  }
  function reset() {
    setTerm('')
    setFilters({ ...initialFilters, size })
    search.current?.focus()
  }
  function jump(n: number) {
    setFilters({
      ...filters,
      page: n,
      before: audit && n > page ? [...before, rows.at(-1)!.seq] : before.slice(0, n - 1),
    })
    window.scrollTo(0, 0)
  }
  return (
    <>
      <PageHeading
        title={views[view]}
        description={descriptions[view]}
        badge={
          space?.requireApproval && (
            <Badge variant="secondary">
              <ShieldCheck />
              双人审批
            </Badge>
          )
        }
        actions={
          configs && (
            <>
              <Protection />
              <Button variant="outline" id="transfer" onClick={() => open({ kind: 'transfer' })}>
                <ArrowLeftRight />
                {mayImport ? '导入 / 导出' : '导出配置'}
              </Button>
              {canEdit && (
                <Button id="create" onClick={() => open({ kind: 'create' })}>
                  <Plus />
                  新建配置
                </Button>
              )}
            </>
          )
        }
      />
      <Card className="list-panel min-w-0 gap-0 py-0 shadow-none" aria-label={views[view]}>
        <div className="filters">
          <InputGroup className="search h-10">
            <InputGroupAddon>
              <Search aria-hidden="true" />
            </InputGroupAddon>
            <InputGroupInput
              type="search"
              ref={search}
              id="q"
              value={q}
              aria-keyshortcuts="/"
              aria-label="搜索配置"
              placeholder={
                configs
                  ? '搜索 Data ID、分组、说明或正文'
                  : audit
                    ? '搜索 Data ID、分组、说明或操作人'
                    : '搜索 Data ID、分组或说明'
              }
              onCompositionStart={() => setComposing(true)}
              onCompositionEnd={() => setComposing(false)}
              onChange={(event) => filter({ q: event.target.value })}
              onKeyDown={(event) => {
                if (event.key === 'Enter' && !event.nativeEvent.isComposing && !composing) setTerm(q)
              }}
            />
            {!q && (
              <InputGroupAddon align="inline-end">
                <Kbd aria-hidden="true">/</Kbd>
              </InputGroupAddon>
            )}
          </InputGroup>
          <div className="group-filter relative">
            <Choice
              id="group"
              className="w-full data-[size=default]:h-10"
              icon={<ListFilter />}
              value={group}
              aria-label="分组筛选"
              onChange={(group) => filter({ group })}
              options={[['', '全部分组'], ...groups.map((g) => [g, g] as const)]}
            />
          </div>
          <Button variant="ghost" className="reset" onClick={reset} disabled={!filtered}>
            <RotateCcw />
            重置
          </Button>
          <span className="sort-hint">
            <ArrowDownWideNarrow />
            {audit ? '最新发布在前' : '最近更新在前'}
          </span>
        </div>
        {query.error ? (
          <Failure error={query.error} retry={query.refetch} />
        ) : loading ? (
          <Loading />
        ) : (
          <>
            <ConfigTable rows={rows} gray={gray} />
            {!rows.length && (
              <EmptyState
                icon={filtered ? <SearchX /> : configs ? <Files /> : audit ? <History /> : <Trash2 />}
                title={
                  filtered ? '没有匹配的配置' : configs ? '暂无配置' : audit ? '暂无发布记录' : '回收站为空'
                }
                description={
                  filtered
                    ? '请尝试其他关键词或分组。'
                    : configs
                      ? canEdit
                        ? mayImport
                          ? '新建配置，或从 JSON 文件导入。'
                          : '可以新建配置并提交审批。'
                        : '当前命名空间还没有发布配置。'
                      : audit
                        ? '配置发生变更后，发布记录会显示在这里。'
                        : '被移入回收站的配置会显示在这里。'
                }
              >
                {filtered ? (
                  <Button variant="outline" onClick={reset}>
                    清空筛选
                  </Button>
                ) : (
                  configs &&
                  canEdit && (
                    <Button variant="outline" onClick={() => open({ kind: 'create' })}>
                      <FilePlus2 />
                      新建配置
                    </Button>
                  )
                )}
              </EmptyState>
            )}
          </>
        )}
        {!query.error && (
          <div className="pagination" aria-busy={loading}>
            {loading ? (
              <span className="sr-only">正在查询</span>
            ) : (
              <span aria-live="polite">
                {audit ? '本页' : '共'} <strong id="count">{total}</strong> 条
                {!audit && !!total && (
                  <span className="range">
                    ，显示 {(page - 1) * size + 1}–{Math.min(page * size, total)}
                  </span>
                )}
              </span>
            )}
            {!audit && (
              <Choice
                id="pageSize"
                value={String(size)}
                size="sm"
                aria-label="每页条数"
                onChange={(value) => filter({ size: Number(value) })}
                options={[10, 20, 50, 100].map((n) => [String(n), `${n} 条 / 页`])}
              />
            )}
            {!loading && (
              <nav aria-label="翻页">
                <Button
                  size="icon-sm"
                  variant="outline"
                  disabled={page <= 1}
                  onClick={() => jump(page - 1)}
                  aria-label="上一页"
                >
                  <ChevronLeft />
                </Button>
                {audit ? (
                  <span className="px-2">第 {page} 页</span>
                ) : (
                  pageRange(page, pages).map((n, i) =>
                    n ? (
                      <Button
                        size="icon-sm"
                        key={n}
                        aria-current={n === page ? 'page' : undefined}
                        variant={n === page ? 'default' : 'ghost'}
                        aria-label={`第 ${n} 页`}
                        onClick={() => jump(n)}
                      >
                        {n}
                      </Button>
                    ) : (
                      <span key={`gap-${i}`} className="px-0.5">
                        …
                      </span>
                    ),
                  )
                )}
                <Button
                  id="more"
                  size="icon-sm"
                  variant="outline"
                  disabled={audit ? rows.length < 100 : page >= pages}
                  onClick={() => jump(page + 1)}
                  aria-label="下一页"
                >
                  <ChevronRight />
                </Button>
              </nav>
            )}
          </div>
        )}
      </Card>
    </>
  )
}

function pageRange(page: number, total: number) {
  const range: number[] = []
  for (const n of Array.from(new Set([1, page - 1, page, page + 1, total])).filter(
    (n) => n > 0 && n <= total,
  )) {
    if (range.length && n > range.at(-1)! + 1) range.push(0)
    range.push(n)
  }
  return range
}

function ConfigTable({ rows, gray }: { rows: Meta[]; gray: Set<string> }) {
  const { view, inspect, canEdit } = useConsole()
  const audit = view === 'audit'
  const columns: ColumnDef<Meta>[] = [
    {
      id: 'name',
      header: '配置标识 (Data ID)',
      cell: ({ row: { original: m } }) => (
        <div className="flex min-w-0 items-center gap-3">
          <FileIcon format={m.format} />
          <div className="min-w-0">
            <Button
              variant="link"
              className="block h-auto max-w-full truncate p-0 text-left font-semibold text-foreground hover:text-primary"
              onClick={() => inspect(m)}
            >
              {m.dataId}
            </Button>
            {m.sensitive && <span className="text-xs font-medium text-primary">敏感 · 正文已隐藏</span>}
            <span className="compact-group truncate">
              {m.group} · {m.format.toUpperCase()}
            </span>
            <span className="compact-status truncate">
              {audit ? actions[m.action] : m.deleted ? '已删除' : gray.has(keyOf(m)) ? '灰度中' : '已发布'} v
              {m.version}
            </span>
            {m.note && (
              <span className="row-note truncate" title={m.note}>
                {m.note}
              </span>
            )}
          </div>
        </div>
      ),
    },
    {
      id: 'group',
      header: '分组',
      cell: ({ row }) => (
        <span className="block truncate" title={row.original.group}>
          {row.original.group}
        </span>
      ),
    },
    {
      id: 'format',
      header: '格式',
      cell: ({ row }) => <span className="format">{row.original.format.toUpperCase()}</span>,
    },
    {
      id: 'version',
      header: '版本',
      cell: ({ row }) => <span className="version">v{row.original.version}</span>,
    },
    {
      id: 'status',
      header: audit ? '变更操作' : '状态',
      cell: ({ row: { original: m } }) =>
        audit ? (
          <span>
            {actions[m.action]} v{m.version}
          </span>
        ) : m.deleted ? (
          <span className="text-muted-foreground">已删除</span>
        ) : gray.has(keyOf(m)) ? (
          <span className="state gray">
            <Radio />
            灰度中
          </span>
        ) : (
          <span className="state">
            <CircleCheck />
            已发布
          </span>
        ),
    },
    {
      id: 'updated',
      header: view === 'trash' ? '删除时间 / 操作人' : '最近更新 / 操作人',
      cell: ({ row: { original: m } }) => (
        <div>
          <time dateTime={m.updated}>{date(m.updated)}</time>
          <span className="block truncate text-xs text-muted-foreground" title={m.author}>
            {m.author}
          </span>
        </div>
      ),
    },
    {
      id: 'actions',
      header: '操作',
      cell: ({ row }) => (
        <RowActions
          meta={row.original}
          gray={gray.has(keyOf(row.original))}
          editable={canEdit && view === 'configs' && !row.original.sensitive}
        />
      ),
    },
  ]
  const table = useReactTable({
    data: rows,
    columns,
    getCoreRowModel: getCoreRowModel(),
    getRowId: (row) => String(row.seq),
    manualPagination: true,
  })
  return (
    <Table className="config-table" aria-label={views[view]}>
      <TableHeader>
        {table.getHeaderGroups().map((group) => (
          <TableRow key={group.id}>
            {group.headers.map((h) => (
              <TableHead scope="col" key={h.id} className={`col-${h.column.id}`}>
                {flexRender(h.column.columnDef.header, h.getContext())}
              </TableHead>
            ))}
          </TableRow>
        ))}
      </TableHeader>
      <TableBody id="list">
        {table.getRowModel().rows.map((row) => (
          <TableRow
            key={row.id}
            title={row.original.dataId}
            className="row"
            data-seq={row.id}
            onClick={(event) => {
              if (event.target instanceof Element && !event.target.closest('button,[role=menuitem]'))
                inspect(row.original)
            }}
          >
            {row.getVisibleCells().map((c) => (
              <TableCell key={c.id} className={`col-${c.column.id}`}>
                {flexRender(c.column.columnDef.cell, c.getContext())}
              </TableCell>
            ))}
          </TableRow>
        ))}
      </TableBody>
    </Table>
  )
}

function RowActions({ meta, gray, editable }: { meta: Meta; gray: boolean; editable: boolean }) {
  const { view, inspect, open } = useConsole()
  return (
    <div className="row-actions" onClick={(event) => event.stopPropagation()}>
      <Button variant="ghost" className="text-primary" size="sm" onClick={() => inspect(meta)}>
        {view === 'trash' ? '查看历史' : '详情'}
      </Button>
      {editable && (
        <Button
          variant="ghost"
          size="sm"
          className="row-edit text-primary"
          data-edit={meta.dataId}
          onClick={() => (gray ? inspect(meta, 'gray') : open({ kind: 'edit', meta }))}
        >
          {gray ? '灰度' : '编辑'}
        </Button>
      )}
      {view === 'configs' && (
        <DropdownMenu modal={false}>
          <DropdownMenuTrigger asChild>
            <Button variant="ghost" size="icon-sm" aria-label={`${meta.dataId} 更多操作`}>
              <Ellipsis />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            {editable && !gray && (
              <DropdownMenuItem className="menu-edit" onSelect={() => open({ kind: 'edit', meta })}>
                编辑配置
              </DropdownMenuItem>
            )}
            <DropdownMenuItem onSelect={() => inspect(meta, 'history')}>
              <History />
              历史版本
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={() => inspect(meta, 'gray')}>
              <Radio />
              灰度与监听
            </DropdownMenuItem>
            {editable && (
              <DropdownMenuItem onSelect={() => open({ kind: 'clone', meta })}>
                <CopyPlus />
                克隆配置
              </DropdownMenuItem>
            )}
            {editable && !gray && (
              <>
                <DropdownMenuSeparator />
                <DropdownMenuItem variant="destructive" onSelect={() => open({ kind: 'delete', meta })}>
                  <Trash2 />
                  移入回收站
                </DropdownMenuItem>
              </>
            )}
          </DropdownMenuContent>
        </DropdownMenu>
      )}
    </div>
  )
}
