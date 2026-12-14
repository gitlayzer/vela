import { useCallback, useId, useLayoutEffect, useRef } from 'react'
import { toast } from 'sonner'

type Kind = 'success' | 'error'
export type Notice = (message: string, kind?: Kind, scope?: string) => void
const quietMs = 800
export const maxVisible = 3

// One lifetime per signed-in workspace. Never use the copied text, a token or a response body as an ID.
export function useNotices() {
  const toasterId = useId()
  const state = useRef({
    live: true,
    last: new Map<string, number>(),
    visible: new Map<string, number | string>(),
  })
  useLayoutEffect(() => {
    const current = state.current
    current.live = true
    return () => {
      current.live = false
      current.visible.forEach((id) => toast.dismiss(id))
      current.visible.clear()
      current.last.clear()
    }
  }, [])
  const notice = useCallback<Notice>(
    (message, kind = 'success', scope = message) => {
      const { live, last, visible } = state.current
      if (!live || !message) return
      const now = performance.now()
      // Leading debounce per operation. Repeated events only move the quiet window, never the toast deadline.
      for (const [key, at] of last) if (now - at >= quietMs) last.delete(key)
      const key = kind + ':' + scope
      const repeated = last.has(key)
      last.set(key, now)
      if (repeated || visible.has(key)) return
      function remove(k: string) {
        const previous = visible.get(k)
        if (previous !== undefined) {
          visible.delete(k)
          toast.dismiss(previous)
        }
      }
      // A successful retry supersedes a failure for this action, and vice versa.
      const other = (kind === 'success' ? 'error:' : 'success:') + scope
      last.delete(other)
      remove(other)
      if (visible.size >= maxVisible) remove(visible.keys().next().value!)
      const release = ({ id }: { id: number | string }) => {
        if (visible.get(key) === id) visible.delete(key)
      }
      const id = toast[kind](message, {
        toasterId,
        duration: kind === 'error' ? 5500 : 3200,
        onDismiss: release,
        onAutoClose: release,
      })
      visible.set(key, id)
    },
    [toasterId],
  )
  return { notice, toasterId }
}
