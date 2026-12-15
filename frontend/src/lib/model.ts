export const formats = ['yaml', 'json', 'properties', 'toml', 'text'] as const
export type Format = (typeof formats)[number]
export const actions = {
  publish: '发布',
  rollback: '回滚',
  delete: '删除',
  archive: '空间归档',
  restore: '恢复',
  promote: '灰度转全量',
  gray: '灰度发布',
}
export const statuses = { pending: '待审批', approved: '已通过', rejected: '已驳回', withdrawn: '已撤回' }
export const roles = {
  admin: '总管理员',
  app: '应用',
  viewer: '只读成员',
  auditor: '安全审计员',
  editor: '普通开发者',
  publisher: '审批管理员',
}
export type Principal = { name: string; role: keyof typeof roles; spaces: string[] }
export type User = Principal & {
  role: Exclude<Principal['role'], 'app'>
  disabled: boolean
  mustChange: boolean
  version: number
  createdAt: string
}
export type Approver = Pick<User, 'name' | 'role'>
export type Channel = {
  securityAlerts?: boolean
  id: string
  name: string
  kind: 'feishu' | 'lark'
  createdAt: string
  status?: 'pending' | 'sending' | 'sent' | 'failed' | 'cancelled'
  attempts?: number
}
export type Token = Principal & { id: string; createdAt: string; expiresAt?: string }
export type Space = {
  id: string
  name: string
  version: number
  count: number
  deleted: number
  gray: number
  requireApproval: boolean
  archived: boolean
  archivedAt?: string
  affected?: number
}
export type Catalog = { spaces: Space[]; archived: Space[]; principal: Principal }
export type Key = { namespace: string; group: string; dataId: string }
export type Meta = Key & {
  sensitive?: boolean
  seq: number
  version: number
  format: Format
  action: keyof typeof actions
  from?: number
  hash: string
  size: number
  updated: string
  author: string
  note: string
  deleted: boolean
}
export type Snapshot = Meta & { content: string }
export type List = { items: Meta[]; total: number; groups: string[]; grayKeys: string[] }
export type Gray = { candidate: Snapshot; instances: string[] | null; percent: number; revision: number }
export type Current = { gray: Gray | null; current: Meta | null; listeners: number }
export type Change = {
  expectedVersion: number
  note: string
  format?: Format
  content?: string
  targetVersion?: number
}
export type Operation = 'publish' | 'rollback' | 'delete'
export type Proposal = Key & {
  sensitive?: boolean
  id: string
  operation: Operation
  status: keyof typeof statuses
  request: Change
  submitted: string
  author: string
  assignee?: string
  reviewer?: string
  reason?: string
  decided?: string
  published?: number
}
export type Status = {
  storage: string
  version: string
  ready: boolean
  encrypted: boolean
  streams: number
  maxStreams: number
  connections?: number
  poolMax?: number
}
export type Event = {
  id: number
  namespace: string
  action: string
  actor: string
  detail: string
  updated: string
}

export const keyOf = (m: Key) => `${m.namespace}/${m.group}/${m.dataId}`
export const path = (m: Key) => `/v1/configs/${keyOf(m)}`
export const revision = (m: Key, version: number) => `${path(m)}/revisions/${version}`
export const date = (value: string) => new Date(value).toLocaleString('sv-SE').slice(0, 19)
export const sizeOf = (text: string) => new TextEncoder().encode(text).length
export const validID = /^[a-zA-Z0-9_][a-zA-Z0-9_.\-]{0,127}$/
export const idHelp = '最多 128 个字符，使用字母、数字、下划线、点或短横线，不能以点或短横线开头。'
