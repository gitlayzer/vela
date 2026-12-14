import { lazy, Suspense, useEffect, useRef, useState, type FormEvent } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { Login } from '@/components/login'
import { passwordIssue } from '@/components/password'
import { Spinner } from '@/components/ui/spinner'
import { useAction } from '@/hooks/use-action'
import { ApiError, createApi, type Api } from '@/lib/api'
import type { Catalog } from '@/lib/model'
import type { Session } from '@/Workspace'
import './styles.css'
import './detail.css'

const Workspace = lazy(() => import('@/Workspace'))
type SignIn = { token: string; mustChange: boolean; expiresAt: string }
type Access = { api: Api; revoke: () => Promise<void>; expiresAt: string; workspace?: Session }
type Issue = { field: string; message: string }
const expired = '会话已失效，请重新登录。'

function App() {
  const [access, setAccess] = useState<Access>()
  const [name, setName] = useState('')
  const [issue, setIssue] = useState<Issue>()
  const [changed, setChanged] = useState(false)
  const { busy, run } = useAction()
  const generation = useRef(0)
  const temporary = useRef('')

  function clear(keepRoute: boolean, message = '') {
    generation.current++
    temporary.current = ''
    if (!keepRoute) {
      history.replaceState(null, '', location.pathname + location.search)
      setName('')
    }
    setAccess(undefined)
    setIssue(message ? { field: 'loginName', message } : undefined)
  }
  function logout() {
    if (!access) return
    // Remove the workspace immediately. Revocation must outlive cancellation of pending page requests.
    clear(!access.workspace)
    access.api.close()
    const current = generation.current
    void access.revoke().catch((error) => {
      if (current === generation.current && !(error instanceof ApiError && error.status === 401))
        setIssue({ field: 'loginName', message: '已退出本页，但未确认服务端会话已注销。' })
    })
  }
  function passwordChanged() {
    if (!access) return
    access.api.close()
    clear(true)
    setChanged(true)
  }
  useEffect(() => {
    if (!access) return
    const timer = window.setTimeout(
      () => {
        access.api.close()
        clear(!access.workspace, expired)
      },
      Math.max(0, Date.parse(access.expiresAt) - Date.now()),
    )
    return () => window.clearTimeout(timer)
  }, [access])

  async function login(form: HTMLFormElement) {
    setChanged(false)
    const data = new FormData(form)
    const user = String(data.get('name') ?? '').trim()
    const password = String(data.get('password') ?? '')
    if (!user || !password) {
      setIssue(
        !user
          ? { field: 'loginName', message: '请输入用户名。' }
          : { field: 'loginPassword', message: '请输入密码。' },
      )
      return
    }
    const current = ++generation.current
    setName(user)
    setIssue(undefined)
    form.reset()
    let grant: SignIn
    try {
      grant = await createApi('', () => {}).json<SignIn>('/v1/login', 'POST', { name: user, password })
      if (!grant.token || !Number.isFinite(Date.parse(grant.expiresAt)))
        throw new Error('登录响应不完整，请重新登录。')
    } catch (err) {
      const message =
        err instanceof ApiError && err.status === 401
          ? '用户名或密码不正确，请重试。'
          : err instanceof Error
            ? err.message
            : '登录失败，请重试。'
      setIssue({ field: 'loginPassword', message })
      return
    }
    // Failed sign-in and restricted first login must not lose a notification's deep link.
    let established = false
    const api = createApi(grant.token, () => {
      if (generation.current === current) {
        api.close()
        clear(!established, expired)
      }
    })
    const revoke = () => createApi(grant.token, () => {}).json<void>('/v1/logout', 'POST', {})
    const next = { api, revoke, expiresAt: grant.expiresAt }
    if (grant.mustChange) {
      temporary.current = password
      setAccess(next)
      return
    }
    try {
      const catalog = await api.json<Catalog>('/v1/spaces')
      const client = new QueryClient({
        defaultOptions: {
          queries: {
            gcTime: 0,
            retry: false,
            refetchOnWindowFocus: false,
            refetchOnReconnect: false,
            networkMode: 'always',
          },
        },
      })
      established = true
      setAccess({ ...next, workspace: { api, catalog, client } })
    } catch (err) {
      api.close()
      void revoke().catch(() => {})
      if (generation.current === current)
        setIssue({
          field: 'loginPassword',
          message: err instanceof Error ? err.message : '无法加载工作区，请重新登录。',
        })
    }
  }

  async function changePassword(form: HTMLFormElement) {
    if (!access || access.workspace) return
    const data = new FormData(form)
    const newPassword = String(data.get('newPassword') ?? '')
    const problem = passwordIssue(temporary.current, newPassword, String(data.get('confirmPassword') ?? ''))
    setIssue(problem)
    if (problem) return
    const current = generation.current
    try {
      await access.api.json('/v1/password', 'POST', { currentPassword: temporary.current, newPassword })
      if (generation.current === current) passwordChanged()
    } catch (err) {
      if (generation.current === current)
        setIssue({ field: 'newPassword', message: err instanceof Error ? err.message : '修改失败，请重试。' })
    }
  }

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    const form = event.currentTarget
    void run(() => (access ? changePassword(form) : login(form)))
  }
  const session = access?.workspace
  if (session)
    return (
      <QueryClientProvider client={session.client}>
        <Suspense
          fallback={
            <div role="status" className="grid min-h-dvh place-items-center">
              <Spinner />
            </div>
          }
        >
          <Workspace session={session} logout={logout} passwordChanged={passwordChanged} />
        </Suspense>
      </QueryClientProvider>
    )
  return (
    <Login
      key={access ? 'password' : 'login'}
      name={name}
      changing={!!access}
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
