import { useRef, useState } from 'react'

// React may batch state updates. Lock immediately, before awaiting any browser or network operation.
export function useAction() {
  const locked = useRef(false)
  const [busy, setBusy] = useState(false)
  async function run(action: () => Promise<unknown>) {
    if (locked.current) return
    locked.current = true
    setBusy(true)
    try {
      await action()
    } finally {
      locked.current = false
      setBusy(false)
    }
  }
  return { locked, busy, run }
}
