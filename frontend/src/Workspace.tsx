import { lazy, Suspense, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { useQuery, type QueryClient } from '@tanstack/react-query'
import { Toaster } from '@/components/ui/sonner'
import { useNotices, maxVisible } from '@/hooks/use-notices'
import { SidebarInset, SidebarProvider } from '@/components/ui/sidebar'
import { Navigation, WorkspaceHeader } from '@/components/navigation'
import { EmptyState } from '@/components/page'
import { Failure, Loading } from '@/components/shared'
import {
  Console,
  initialFilters,
  useConsole,
  views,
  globalView,
  type Panel,
  type Tab,
  type View,
  type Filters,
} from '@/console'
import { allowedRoute, readRoute, routeHash, type Route } from '@/navigation'
import { type Api } from '@/lib/api'
import { keyOf, type Catalog, type Meta } from '@/lib/model'
import { Detail, GuidePage } from '@/Detail'
import { Compare, DeleteConfig, Editor, GrayDecision } from '@/Editor'

const Security = lazy(() => import('@/Security'))
const SpaceEditor = lazy(() => import('@/Admin').then((m) => ({ default: m.SpaceEditor })))
const Transfer = lazy(() => import('@/Admin').then((m) => ({ default: m.Transfer })))
const ListPage = lazy(() => import('@/ListPage'))
const Approvals = lazy(() => import('@/Approvals').then((m) => ({ default: m.Approvals })))
const Spaces = lazy(() => import('@/Admin').then((m) => ({ default: m.Spaces })))
const Tokens = lazy(() => import('@/Admin').then((m) => ({ default: m.Tokens })))
const Users = lazy(() => import('@/Users').then((m) => ({ default: m.Users })))
const Account = lazy(() => import('@/Users').then((m) => ({ default: m.Account })))
const Ops = lazy(() => import('@/Admin').then((m) => ({ default: m.Ops })))

export type Session = { api: Api; catalog: Catalog; client: QueryClient }
export default function Workspace({
  session,
  logout,
  passwordChanged,
}: {
  session: Session
  logout: () => void
  passwordChanged: () => void
}) {
  const { api, client } = session
  const spaces = useQuery({
    queryKey: ['/v1/spaces'],
    queryFn: ({ signal }) => api.json<Catalog>('/v1/spaces', 'GET', undefined, signal),
    initialData: session.catalog,
    refetchOnMount: false,
  })
  const catalog = spaces.data
  const admin = catalog.principal.role === 'admin'
  const publisher = admin || catalog.principal.role === 'publisher'
  const [route, setRoute] = useState(() => readRoute(catalog))
  const { namespace, view, id } = allowedRoute(route, catalog)
  const space = catalog.spaces.find((n) => n.id === namespace)
  const [selected, select] = useState<Meta | null>(null)
  const [tab, setTab] = useState<Tab>('body')
  const [filters, setFilters] = useState(initialFilters)
  const [panel, setPanel] = useState<Panel | null>(null)
  const { notice, toasterId } = useNotices()
  const main = useRef<HTMLDivElement>(null)
  const active = useRef<{ route: Route; panel: Panel | null } | null>(null)
  useLayoutEffect(() => {
    active.current = { route, panel }
    return () => {
      active.current = null
    }
  }, [route, panel])
  function current() {
    return active.current?.route === route && active.current.panel === panel
  }
  const stale = route.namespace !== namespace || route.view !== view || route.id !== id
  useEffect(
    () => () => {
      api.close()
      client.clear()
    },
    [client, api],
  )
  function back() {
    select(null)
    setTab('body')
  }
  function reset(next: Route) {
    setPanel(null)
    setFilters(initialFilters)
    back()
    setRoute(next)
  }
  useEffect(() => {
    const hash = routeHash({ view, namespace, id })
    if (location.hash !== hash) history.replaceState(null, '', hash)
    // Archive and grant changes can invalidate an open detail or form.
    if (stale) reset({ view, namespace, id })
    function pop() {
      reset(readRoute(catalog, namespace))
    }
    window.addEventListener('popstate', pop)
    return () => window.removeEventListener('popstate', pop)
  }, [catalog, route, namespace, view, id, stale])
  useEffect(() => {
    const tabs = { body: '配置详情', history: '历史版本', gray: '灰度与监听', access: '接入方式' }
    const detail = view === 'users' ? '通知渠道' : '申请详情'
    document.title = `Vela 星帆 - ${id ? detail : selected ? tabs[tab] : views[view]}`
  }, [selected, view, tab, id])
  useEffect(() => {
    main.current?.focus({ preventScroll: true })
    window.scrollTo(0, 0)
  }, [selected, view, namespace, id])
  function refresh() {
    void client.invalidateQueries({}, { cancelRefetch: false })
  }
  function go(next: Route) {
    if (!current()) return
    const hash = routeHash(next)
    if (location.hash !== hash) history.pushState(null, '', hash)
    else refresh()
    reset(next)
  }
  function navigate(view: View, ns = namespace) {
    go({ view, namespace: ns })
  }
  function inspect(meta: Meta, tab: Tab = 'body') {
    select(meta)
    setTab(view === 'trash' ? 'history' : tab)
  }
  function done(message: string, saved?: Meta, nextTab: Tab = 'body', outcome?: string) {
    // A completed request may outlive the page that launched it, e.g. after Back.
    if (!current()) {
      if (active.current) {
        void client.invalidateQueries()
        notice(message, 'success', outcome)
      }
      return
    }
    setPanel(null)
    if (saved) {
      if (saved.namespace !== namespace || view !== 'configs') navigate('configs', saved.namespace)
      if (saved.deleted) back()
      else {
        select(saved)
        setTab(nextTab)
      }
    }
    void client.invalidateQueries()
    notice(message, 'success', outcome ?? (saved ? `${message}/${keyOf(saved)}/${saved.version}` : undefined))
  }
  return (
    <Console.Provider
      value={{
        api,
        catalog,
        space,
        admin,
        publisher,
        canEdit: publisher || catalog.principal.role === 'editor',
        view,
        selected,
        tab,
        setTab,
        open: setPanel,
        back,
        inspect,
        notice,
        navigate,
        review: (id) => go({ view: 'approvals', namespace, id }),
        channels: (id) => go({ view: 'users', namespace, id }),
        passwordChanged,
        done,
      }}
    >
      <SidebarProvider>
        <Navigation />
        <SidebarInset className="min-w-0 bg-muted">
          <WorkspaceHeader refresh={refresh} refreshing={spaces.isFetching} logout={logout} />
          <div ref={main} tabIndex={-1} className="workbench outline-none" data-page={view}>
            {spaces.error && (
              <div className="mb-4">
                <Failure error={spaces.error} retry={spaces.refetch} />
              </div>
            )}
            <Suspense fallback={<Loading />}>
              {!stale && (
                <Content
                  key={`${view}/${globalView(view) ? '' : namespace}`}
                  id={id}
                  filters={filters}
                  setFilters={setFilters}
                />
              )}
            </Suspense>
          </div>
        </SidebarInset>
      </SidebarProvider>
      <Suspense fallback={<Loading />}>{!stale && panel && <Panels key={panel.kind} panel={panel} />}</Suspense>
      <Toaster
        id={toasterId}
        position="top-center"
        visibleToasts={maxVisible}
        expand
        closeButton
        offset={18}
        mobileOffset={12}
        gap={10}
        customAriaLabel="操作消息，按 Alt + T 聚焦"
        toastOptions={{
          closeButtonAriaLabel: '关闭消息',
          classNames: { toast: 'wrap-anywhere', success: 'text-foreground', error: 'text-destructive' },
        }}
      />
    </Console.Provider>
  )
}

function Content({
  id,
  filters,
  setFilters,
}: {
  id?: string
  filters: Filters
  setFilters: React.Dispatch<React.SetStateAction<Filters>>
}) {
  const { view, selected, space, admin } = useConsole()
  if (!space && !globalView(view))
    return <EmptyState title="暂无可用空间" description="请联系管理员确认空间授权。" />
  switch (view) {
    case 'spaces':
      return admin ? <Spaces /> : null
    case 'users':
      return admin ? <Users name={id} /> : null
    case 'security':
      return <Security />
    case 'account':
      return <Account />
    case 'tokens':
      return admin ? <Tokens /> : null
    case 'ops':
      return admin ? <Ops /> : null
    case 'approvals':
      return <Approvals id={id} />
    case 'guide':
      return <GuidePage />
    default:
      return selected ? (
        <Detail key={`${keyOf(selected)}/${selected.version}`} meta={selected} />
      ) : (
        <ListPage view={view} filters={filters} setFilters={setFilters} />
      )
  }
}

function Panels({ panel }: { panel: Panel }) {
  switch (panel.kind) {
    case 'create':
      return <Editor />
    case 'edit':
    case 'clone':
      return <Editor meta={panel.meta} clone={panel.kind === 'clone'} />
    case 'gray':
      return <Editor meta={panel.meta} gray={panel.gray} />
    case 'cancel':
    case 'promote':
      return <GrayDecision meta={panel.meta} gray={panel.gray} promote={panel.kind === 'promote'} />
    case 'delete':
      return <DeleteConfig meta={panel.meta} />
    case 'compare':
      return <Compare meta={panel.meta} target={panel.target} />
    case 'newSpace':
      return <SpaceEditor mode="newSpace" />
    case 'editSpace':
    case 'archive':
    case 'restore':
      return <SpaceEditor mode={panel.kind} space={panel.space} />
    case 'transfer':
      return <Transfer />
  }
}
