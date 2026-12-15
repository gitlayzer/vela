import { lazy, Suspense, useEffect, useRef, useState, type FormEvent } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { Login } from '@/components/login'
import { passwordIssue } from '@/components/password'
import { Button } from '@/components/ui/button'
import { Spinner } from '@/components/ui/spinner'
import { useAction } from '@/hooks/use-action'
import { ApiError, createApi, type Api } from '@/lib/api'
import type { Catalog } from '@/lib/model'
import type { Session } from '@/Workspace'
import './styles.css'
import './detail.css'

const Workspace = lazy(() => import('@/Workspace'))
type Grant = { name: string; sessionId: string; mustChange: boolean; expiresAt: string }
type Access = { api: Api; grant: Grant; workspace?: Session }
type Issue = { field: string; message: string }
const expired = '会话已失效，请重新登录。'
const tabs = typeof BroadcastChannel === 'function' ? new BroadcastChannel('vela:console') : null

// This per-login cancellation flag cannot authenticate a request. Persist it in
// both places: localStorage may become unreadable between logout and reload.
function logoutPending(id: string) {
  const key = `vela-logout-${id}`
  try {
    if (localStorage.getItem(key)) return true
  } catch { /* Storage can be disabled independently of cookies. */ }
  return document.cookie.split('; ').includes(`${key}=1`)
}

function markLogout(id: string, pending: boolean) {
  const key = `vela-logout-${id}`
  try {
    if (pending) localStorage.setItem(key, '1')
    else localStorage.removeItem(key)
  } catch { /* Still write the independent cookie marker. */ }
  try {
    const secure = location.protocol === 'https:' ? '; Secure' : ''
    document.cookie = `${key}=1; Path=/; Max-Age=${pending ? 8 * 3600 : 0}; SameSite=Strict${secure}`
  } catch { /* Neither store may prevent server-side revocation. */ }
}

function Loading() {
  return <div role="status" aria-label="正在加载" className="grid min-h-dvh place-items-center"><Spinner /></div>
}

function App() {
  const [access, setAccess] = useState<Access>()
  const [loading, setLoading] = useState<'resume' | 'logout' | null>('resume')
  const [retry, setRetry] = useState('')
  const [name, setName] = useState('')
  const [issue, setIssue] = useState<Issue>()
  const [changed, setChanged] = useState(false)
  const { busy, run } = useAction()
  const generation = useRef(0)
  const active = useRef<Api | undefined>(undefined)
  const temporary = useRef('')

  function clear(keepRoute: boolean, message = '') {
    generation.current++
    active.current?.close()
    active.current = undefined
    temporary.current = ''
    if (!keepRoute) {
      history.replaceState(null, '', location.pathname + location.search)
      setName('')
    }
    setAccess(undefined)
    setLoading(null)
    setRetry('')
    setIssue(message ? { field: 'loginName', message } : undefined)
  }

  async function revoke(id: string, notify = false) {
    // Persist only a logout intent with the public binding, never a credential.
    // If offline, even a reload must finish revocation before opening a workspace.
    const current = generation.current
    setLoading('logout')
    if (notify) {
      markLogout(id, true)
      tabs?.postMessage({ logout: id })
    }
    try {
      await createApi(id, () => {}).json<void>('/v1/logout', 'POST', {})
    } catch (err) {
      if (!(err instanceof ApiError && err.status === 401)) {
        if (current === generation.current) setRetry('未能确认服务端已退出，请检查网络后重试。')
        return
      }
    } finally {
      if (current === generation.current) setLoading(null)
    }
    markLogout(id, false)
  }

  function logout() {
    if (!access || active.current !== access.api) return
    clear(!access.workspace)
    void revoke(access.grant.sessionId, true)
  }
  function passwordChanged() {
    if (!access || active.current !== access.api) return
    tabs?.postMessage({ logout: access.grant.sessionId })
    clear(true)
    setChanged(true)
  }

  async function open(grant: Grant, current: number, password = '') {
    if (current !== generation.current) return
    if (!/^[a-f0-9]{32}$/.test(grant.sessionId) || !Number.isFinite(Date.parse(grant.expiresAt)))
      throw new Error('会话响应不完整，请重试。')
    if (logoutPending(grant.sessionId)) {
      await revoke(grant.sessionId)
      return
    }
    let established = false
    const api = createApi(grant.sessionId, () => {
      if (generation.current === current) clear(!established, expired)
    })
    active.current = api
    setName(grant.name)
    if (grant.mustChange) {
      temporary.current = password
      setAccess({ api, grant })
    } else {
      const catalog = await api.json<Catalog>('/v1/spaces')
      if (generation.current !== current) return
      const client = new QueryClient({
        defaultOptions: {
          queries: { gcTime: 0, retry: false, refetchOnWindowFocus: false, refetchOnReconnect: false, networkMode: 'always' },
        },
      })
      established = true
      setAccess({ api, grant, workspace: { api, catalog, client } })
    }
    setLoading(null)
  }

  async function resume(grant?: Grant, password?: string) {
    clear(true)
    setLoading('resume')
    const current = generation.current
    try {
      const api = createApi('', () => {})
      active.current = api
      const existing = grant ?? await api.json<Grant | undefined>('/v1/session')
      if (current !== generation.current) return
      if (existing) await open(existing, current, password)
      else setLoading(null)
    } catch (err) {
      if (current !== generation.current) return
      clear(true)
      if (!(err instanceof ApiError && err.status === 401)) setRetry('暂时无法加载会话，请检查网络或服务状态。')
    }
  }

  useEffect(() => {
    void resume()
    return () => active.current?.close()
  }, [])
  useEffect(() => {
    if (!access) return
    const timer = window.setTimeout(() => {
      if (active.current === access.api) clear(!access.workspace, expired)
    }, Math.max(0, Date.parse(access.grant.expiresAt) - Date.now()))
    return () => window.clearTimeout(timer)
  }, [access])
  useEffect(() => {
    // Read-only check: never refresh the expiry, touch last-active or discard a
    // draft just because a replica is offline. Only one probe may be in flight.
    let probe: Api | undefined
    async function check() {
      if (!access || active.current !== access.api || document.hidden || probe) return
      const request = createApi('', () => {})
      probe = request
      try {
        const grant = await request.json<Grant | undefined>('/v1/session')
        if (probe === request && active.current === access.api && grant?.sessionId !== access.grant.sessionId)
          clear(!access.workspace, expired)
      } catch (err) {
        if (probe === request && active.current === access.api && err instanceof ApiError && err.status === 401)
          clear(!access.workspace, expired)
      } finally {
        if (probe === request) probe = undefined
      }
    }
    function message({ data }: MessageEvent) {
      if (data.logout && data.logout === access?.grant.sessionId) clear(!access?.workspace)
      else if (loading === 'resume') void resume()
      else if (data.login) void check()
    }
    let timer: number | undefined
    function stopChecking() {
      window.clearInterval(timer)
      probe?.close()
      probe = undefined
    }
    function visible() {
      stopChecking()
      if (access && !document.hidden) {
        void check()
        timer = window.setInterval(check, 25_000)
      }
    }
    function shown(event: PageTransitionEvent) {
      if (event.persisted) void resume()
    }
    if (access && !document.hidden) timer = window.setInterval(check, 25_000)
    tabs?.addEventListener('message', message)
    document.addEventListener('visibilitychange', visible)
    window.addEventListener('pageshow', shown)
    return () => {
      stopChecking()
      tabs?.removeEventListener('message', message)
      document.removeEventListener('visibilitychange', visible)
      window.removeEventListener('pageshow', shown)
    }
  }, [access, loading])

  async function login(form: HTMLFormElement) {
    setChanged(false)
    const data = new FormData(form)
    const user = String(data.get('name') ?? '').trim()
    const password = String(data.get('password') ?? '')
    if (!user || !password) {
      setIssue(!user ? { field: 'loginName', message: '请输入用户名。' } : { field: 'loginPassword', message: '请输入密码。' })
      return
    }
    const current = ++generation.current
    setName(user)
    setIssue(undefined)
    form.reset()
    try {
      const api = createApi('', () => {})
      active.current = api
      const submit = () => api.json<Grant>('/v1/login', 'POST', { name: user, password })
      const grant = navigator.locks ? await navigator.locks.request('vela:login', submit) : await submit()
      if (current !== generation.current) return
      tabs?.postMessage({ login: true })
      await resume(grant, password)
    } catch (err) {
      if (current !== generation.current) return
      const message = err instanceof ApiError && err.status === 401 ? '用户名或密码不正确，请重试。'
        : err instanceof Error ? err.message : '登录失败，请重试。'
      setIssue({ field: 'loginPassword', message })
    }
  }

  async function changePassword(form: HTMLFormElement) {
    if (!access || access.workspace) return
    const data = new FormData(form)
    const currentPassword = temporary.current || String(data.get('currentPassword') ?? '')
    const newPassword = String(data.get('newPassword') ?? '')
    const problem = passwordIssue(currentPassword, newPassword, String(data.get('confirmPassword') ?? ''))
    setIssue(problem)
    if (problem) return
    const current = generation.current
    try {
      await access.api.json('/v1/password', 'POST', { currentPassword, newPassword })
      if (generation.current === current) passwordChanged()
    } catch (err) {
      if (generation.current === current) {
        const field = !temporary.current && err instanceof ApiError && err.status === 400 ? 'currentPassword' : 'newPassword'
        setIssue({ field, message: err instanceof Error ? err.message : '修改失败，请重试。' })
      }
    }
  }

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = event.currentTarget
    void run(() => (access ? changePassword(form) : login(form)))
  }
  if (loading) return <Loading />
  if (retry) return (
    <main className="grid min-h-dvh place-items-center p-6">
      <div role="alert" className="space-y-4 text-center">
        <p>{retry}</p>
        <Button onClick={() => void resume()}>重试</Button>
      </div>
    </main>
  )
  const session = access?.workspace
  if (session)
    return (
      <QueryClientProvider client={session.client}>
        <Suspense fallback={<Loading />}>
          <Workspace session={session} logout={logout} passwordChanged={passwordChanged} />
        </Suspense>
      </QueryClientProvider>
    )
  return (
    <Login
      key={access ? 'password' : 'login'}
      name={name}
      changing={!!access}
      askCurrent={!!access && !temporary.current}
      changed={changed}
      clearError={() => {
        setIssue(undefined)
        setChanged(false)
      }}
      busy={busy}
      issue={issue}
      onSubmit={submit}
      logout={logout}
    />
  )
}

createRoot(document.getElementById('root')!).render(<App />)
