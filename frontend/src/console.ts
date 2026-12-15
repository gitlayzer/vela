import type { Notice } from '@/hooks/use-notices'
import { createContext, useContext, useState } from 'react'
import { useInfiniteQuery, useQuery } from '@tanstack/react-query'
import type { Api } from '@/lib/api'
import {
  path,
  type Catalog,
  type Change,
  type Gray,
  type Key,
  type Meta,
  type Operation,
  type Proposal,
  type Space,
} from '@/lib/model'

export const views = {
  configs: '配置列表',
  audit: '发布记录',
  approvals: '变更审批',
  trash: '回收站',
  spaces: '空间管理',
  users: '用户管理',
  account: '个人设置',
  security: '账号安全',
  tokens: '权限管理',
  ops: '系统与审计',
  guide: '接入指南',
}
export type ListView = 'configs' | 'audit' | 'trash'
export const globalView = (v: View) => ['spaces', 'users', 'tokens', 'ops', 'account', 'security'].includes(v)
export type View = keyof typeof views
export type Tab = 'body' | 'gray' | 'history' | 'access'
export type Filters = { q: string; group: string; page: number; size: number; before: number[] }
export const initialFilters: Filters = { q: '', group: '', page: 1, size: 10, before: [] }
export type Panel =
  | { kind: 'create' | 'newSpace' | 'transfer' }
  | { kind: 'edit' | 'clone' | 'delete'; meta: Meta }
  | { kind: 'compare'; meta: Meta; target: number }
  | { kind: 'gray'; meta: Meta; gray: Gray | null }
  | { kind: 'promote' | 'cancel'; meta: Meta; gray: Gray }
  | { kind: 'editSpace' | 'archive' | 'restore'; space: Space }

type ConsoleContext = {
  api: Api
  catalog: Catalog
  space?: Space
  admin: boolean
  publisher: boolean
  canEdit: boolean
  view: View
  selected: Meta | null
  tab: Tab
  setTab: (tab: Tab) => void
  open: (panel: Panel | null) => void
  back: () => void
  inspect: (meta: Meta, tab?: Tab) => void
  notice: Notice
  review: (id?: string) => void
  channels: (name?: string) => void
  passwordChanged: () => void
  navigate: (view: View, namespace?: string) => void
  done: (message: string, saved?: Meta, tab?: Tab, outcome?: string) => void
}
export const Console = createContext<ConsoleContext | null>(null)
export function useConsole() {
  const value = useContext(Console)
  if (!value) throw new Error('缺少登录上下文')
  return value
}

export function useRecord<T>(url?: string) {
  const { api } = useConsole()
  return useQuery({
    queryKey: [url],
    enabled: !!url,
    queryFn: ({ signal }) => api.json<T>(url!, 'GET', undefined, signal),
  })
}

// Publish audit uses global seq, per-key history uses version, approvals and events use id.
export function usePages<T>(url: string, cursor: (row: T) => string | number, limit = 100) {
  const { api } = useConsole()
  const result = useInfiniteQuery({
    queryKey: [url, 'pages'],
    initialPageParam: '',
    queryFn: ({ signal, pageParam }) => {
      const suffix = pageParam ? `${url.includes('?') ? '&' : '?'}before=${pageParam}` : ''
      return api.json<T[]>(url + suffix, 'GET', undefined, signal)
    },
    getNextPageParam: (rows) => (rows.length === limit ? String(cursor(rows[limit - 1])) : undefined),
  })
  return { ...result, rows: result.data?.pages.flat() ?? [] }
}

export function useChanges() {
  const { api, publisher, catalog, done } = useConsole()
  const [assignee, setAssignee] = useState('')
  const required = (ns: string) =>
    !publisher || catalog.spaces.find((n) => n.id === ns)?.requireApproval !== false
  const review = (ns: string) => !!assignee || required(ns)
  async function submit(key: Key, operation: Operation, request: Change) {
    if (review(key.namespace)) {
      if (!request.note.trim()) throw new Error('请填写变更说明。')
      const proposal = await api.json<Proposal>(`${path(key)}/proposals`, 'POST', {
        ...request,
        operation,
        assignee: assignee || undefined,
      })
      done(
        `${key.dataId} 的申请已提交，等待${assignee || '其他管理员'}审批。`,
        undefined,
        undefined,
        `proposal/${proposal.id}`,
      )
      return
    }
    const method = { publish: 'PUT', rollback: 'POST', delete: 'DELETE' }[operation]
    const saved = await api.json<Meta>(
      path(key) + (operation === 'rollback' ? '/rollback' : ''),
      method,
      request,
    )
    const label =
      operation === 'rollback'
        ? 'deleted' in key && key.deleted
          ? '已恢复'
          : '已回滚'
        : saved.deleted
          ? '已移入回收站'
          : '已发布'
    done(`${label} ${saved.dataId} v${saved.version}`, saved)
  }
  return { review, submit, required, assignee, setAssignee }
}
