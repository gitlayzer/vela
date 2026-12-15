import { globalView, views, type View } from '@/console'
import type { Catalog } from '@/lib/model'

// The embedded file server only serves the root HTML. Fragments allow direct
// links without sending the selected namespace or request ID to that server.
export type Route = { view: View; namespace?: string; id?: string }
export function routeHash({ view, namespace, id }: Route) {
  if (view === 'users' && id) return `#/users/${id}`
  const scope = !globalView(view) && namespace ? `/${namespace}` : ''
  return `#/${view}${scope}${view === 'approvals' && scope && id ? `/${id}` : ''}`
}
export function allowedRoute(route: Route, catalog: Catalog): Route {
  const { spaces, principal } = catalog
  if (principal.role === 'auditor') return { view: route.view === 'account' ? 'account' : 'security' }
  const view =
    globalView(route.view) && !['account', 'security'].includes(route.view) && principal.role !== 'admin'
      ? 'configs'
      : route.view
  const found = spaces.find((s) => s.id === route.namespace)
  const namespace = found?.id ?? spaces.find((s) => s.id === 'public')?.id ?? spaces[0]?.id
  if (view === 'users' && route.id && /^[a-z][a-z0-9_.-]{2,47}$/.test(route.id))
    return { view, namespace, id: route.id }
  const id =
    view === 'approvals' && found && route.id && /^[0-9a-f]{16}$/.test(route.id) ? route.id : undefined
  return { view, namespace, id }
}
export function readRoute(catalog: Catalog, previous?: string) {
  const [page, ns, id] = location.hash.slice(2).split('/')
  const view = location.hash.startsWith('#/') && Object.hasOwn(views, page) ? (page as View) : 'configs'
  return allowedRoute(
    { view, namespace: globalView(view) ? previous : ns, id: view === 'users' ? ns : id },
    catalog,
  )
}
