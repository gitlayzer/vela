export class ApiError extends Error {
  readonly status: number
  constructor(status: number, message: string) {
    super(message)
    this.status = status
  }
}

// A session owns its credential and cache. Neither survives logout or reload.
export function createApi(token: string, expired: () => void) {
  const session = new AbortController()
  async function request(url: string, method = 'GET', body?: unknown, signal?: AbortSignal, timeout = 30_000) {
    const signals = [session.signal, AbortSignal.timeout(timeout)]
    if (signal) signals.push(signal)
    let response: Response
    try {
      response = await fetch(url, {
        method,
        mode: 'same-origin',
        redirect: 'error',
        cache: 'no-store',
        signal: AbortSignal.any(signals),
        headers: {
          ...(token && { Authorization: `Bearer ${token}` }),
          ...(body !== undefined && { 'Content-Type': 'application/json' }),
        },
        body: JSON.stringify(body),
      })
    } catch (error) {
      if (session.signal.aborted || signal?.aborted) throw error
      throw new Error(
        method === 'GET' ? '连接失败，请检查网络或服务状态。' : '连接中断，请先核对服务端状态再重试。',
      )
    }
    if (response.status === 401) expired()
    if (!response.ok) {
      const data = await response.json().catch(() => null)
      throw new ApiError(
        response.status,
        typeof data?.error === 'string' && data.error ? data.error : `请求失败（HTTP ${response.status}）`,
      )
    }
    return response
  }
  async function json<T>(url: string, method?: string, body?: unknown, signal?: AbortSignal): Promise<T> {
    const response = await request(url, method, body, signal)
    if (response.status === 204) return undefined as T
    try {
      return await response.json()
    } catch {
      throw new Error('服务响应不完整，请刷新后核对。')
    }
  }
  async function download(url: string, name: string) {
    const response = await request(url, 'GET', undefined, undefined, 300_000)
    const file = await response.blob()
    session.signal.throwIfAborted()
    if (!file.size) throw new Error('下载内容为空，请重试。')
    const link = document.createElement('a')
    link.href = URL.createObjectURL(file)
    link.download = name
    link.click()
    window.setTimeout(() => URL.revokeObjectURL(link.href), 30_000)
  }
  return { json, download, close: () => session.abort() }
}
export type Api = ReturnType<typeof createApi>
