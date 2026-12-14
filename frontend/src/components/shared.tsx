import { useAction } from '@/hooks/use-action'
import { Spinner } from '@/components/ui/spinner'
import { ApiError } from '@/lib/api'
import { ValidatedInput } from '@/components/validated-input'
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert'
import { Field, FieldLabel } from '@/components/ui/field'
import { useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { AlertCircle, Copy, Download, FileBraces, FileText, FileType, SlidersHorizontal, X } from 'lucide-react'
import { Dialog, DialogContent, DialogDescription, DialogTitle } from '@/components/ui/dialog'
import { Sheet, SheetContent, SheetDescription, SheetTitle } from '@/components/ui/sheet'
import {
  AlertDialog,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { useConsole } from '@/console'
import { type Format } from '@/lib/model'
import { cn } from '@/lib/utils'

export type Fields = Record<string, string>
type ModalProps = {
  title: string
  description: ReactNode
  children: ReactNode
  submit?: string
  submitId?: string
  onSubmit?: (values: Fields, data: FormData) => Promise<void>
  cancelId?: string
  cancelLabel?: string
  onCancel?: () => void
  danger?: boolean
  wide?: boolean
  sheet?: boolean
  disabled?: boolean
  extra?: ReactNode
  resetErrorKey?: number
}

// Keep one active surface, including when stepping from a list to a confirmation.
export function Modal(props: ModalProps) {
  const { open } = useConsole()
  const { title, description, children, submit, onSubmit, onCancel, danger, sheet, wide } = props
  const [error, setError] = useState('')
  const { busy, locked, run } = useAction()
  useEffect(() => setError(''), [props.resetErrorKey])
  const cancel = useRef<HTMLButtonElement>(null)
  const close = () => {
    if (locked.current) return
    if (onCancel) onCancel()
    else open(null)
  }
  const Root = danger ? AlertDialog : sheet ? Sheet : Dialog
  const Title = danger ? AlertDialogTitle : sheet ? SheetTitle : DialogTitle
  const Description = danger ? AlertDialogDescription : sheet ? SheetDescription : DialogDescription
  const Content = danger ? AlertDialogContent : sheet ? SheetContent : DialogContent
  async function handle(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!onSubmit || props.disabled) return
    const form = event.currentTarget
    await run(async () => {
      const data = new FormData(form)
      setError('')
      try {
        await onSubmit(Object.fromEntries(data) as Fields, data)
      } catch (err) {
        setError(err instanceof Error ? err.message : '操作失败，请重试。')
      }
    })
  }
  return (
    <Root
      open
      onOpenChange={(visible) => {
        if (!visible) close()
      }}
    >
      <Content
        className={cn('surface', sheet ? 'editor-sheet' : wide && 'surface-wide')}
        {...(!danger && {
          showCloseButton: false,
          onInteractOutside: (event: Event) => {
            if (onSubmit || onCancel) event.preventDefault()
          },
        })}
        onOpenAutoFocus={(event) => {
          const target = danger
            ? cancel.current
            : document.querySelector<HTMLElement>('#modal [data-initial-focus]')
          if (target) {
            event.preventDefault()
            target.focus()
          }
        }}
      >
        <form id="modal" onSubmit={handle} autoComplete="off" aria-busy={busy}>
          <div className="surface-title">
            <Title>
              <span id="modalTitle">{title}</span>
            </Title>
            <Description>{description}</Description>
            {!danger && (
              <Button
                className="absolute top-4 right-3"
                type="button"
                variant="ghost"
                disabled={busy}
                onClick={close}
                aria-label="关闭"
                size="icon-sm"
              >
                <X />
              </Button>
            )}
          </div>
          <div className="dialogBody" inert={busy}>
            {children}
          </div>
          {error && (
            <Alert
              variant="destructive"
              className="max-h-[18dvh] shrink-0 overflow-y-auto rounded-none border-x-0 bg-destructive/5 px-[var(--pad)]"
            >
              <AlertCircle />
              <AlertDescription className="block min-w-0 wrap-anywhere">{error}</AlertDescription>
            </Alert>
          )}
          <div className="actions">
            {props.extra}
            <Button
              ref={cancel}
              id={props.cancelId}
              type="button"
              variant="outline"
              data-close
              disabled={busy}
              onClick={close}
            >
              {props.cancelLabel ?? (onCancel ? '返回列表' : submit ? '取消' : '关闭')}
            </Button>
            {submit && (
              <Button
                id={props.submitId}
                type="submit"
                disabled={busy || props.disabled}
                variant={danger ? 'destructive' : 'default'}
              >
                {busy && <Spinner aria-hidden="true" />}
                {submit}
              </Button>
            )}
          </div>
        </form>
      </Content>
    </Root>
  )
}

export function Note({ required = false }: { required?: boolean }) {
  return (
    <Field className="field">
      <FieldLabel htmlFor="changeNote">变更说明{required && '（必填）'}</FieldLabel>
      <ValidatedInput
        id="changeNote"
        issue="请填写变更说明。"
        name="note"
        maxLength={200}
        required={required}
        placeholder={required ? '简述本次变更的原因' : '说明本次变更的原因（可选）'}
      />
    </Field>
  )
}

export function FileIcon({ format }: { format: Format }) {
  const Icon =
    format === 'json'
      ? FileBraces
      : format === 'properties'
        ? SlidersHorizontal
        : format === 'text'
          ? FileType
          : FileText
  return (
    <span className={`file-icon ${format}`}>
      <Icon aria-hidden="true" />
    </span>
  )
}

export function Loading() {
  return (
    <div role="status" className="flex items-center justify-center gap-2 py-12 text-muted-foreground">
      <Spinner aria-hidden="true" />
      正在加载…
    </div>
  )
}
export function Failure({ error, retry }: { error: Error; retry: () => unknown }) {
  const { busy, run } = useAction()
  return (
    <Alert variant="destructive" className="min-w-0 rounded-lg">
      <AlertCircle />
      <AlertTitle>加载失败</AlertTitle>
      <AlertDescription className="gap-3">
        {error.message}
        <Button
          type="button"
          size="sm"
          variant="outline"
          disabled={busy}
          onClick={() => void run(async () => retry())}
        >
          重试
        </Button>
      </AlertDescription>
    </Alert>
  )
}
export function More({
  result,
  id,
  children,
}: {
  result: {
    isFetching: boolean
    hasNextPage: boolean
    fetchNextPage: (options: { cancelRefetch: false }) => unknown
  }
  id?: string
  children: ReactNode
}) {
  return (
    result.hasNextPage && (
      <Button
        type="button"
        id={id}
        className="w-full"
        disabled={result.isFetching}
        variant="outline"
        onClick={() => result.fetchNextPage({ cancelRefetch: false })}
      >
        {children}
      </Button>
    )
  )
}

export function CopyButton({ value, label = '复制', id }: { value: string; label?: string; id?: string }) {
  const { notice } = useConsole()
  const { busy, run } = useAction()
  const scope = `copy/${id ?? label}`
  async function copy() {
    try {
      await navigator.clipboard.writeText(value)
      notice(label === '复制' ? '已复制' : `已复制${label.slice(2)}`, 'success', scope)
    } catch {
      notice('剪贴板不可用，请手动选择复制。', 'error', scope)
    }
  }
  return (
    <Button
      type="button"
      id={id}
      size="sm"
      variant="outline"
      data-do="copy"
      aria-busy={busy}
      disabled={busy}
      onClick={() => void run(copy)}
    >
      {busy ? <Spinner aria-hidden="true" /> : <Copy />}
      {label}
    </Button>
  )
}

export function DownloadButton({
  id,
  name,
  url,
  children,
}: {
  id: string
  name: string
  url: string
  children: ReactNode
}) {
  const { api, notice } = useConsole()
  const { busy, run } = useAction()
  const scope = `download/${id}`
  async function download() {
    try {
      await api.download(url, name)
      notice(id === 'backupDb' ? '已开始下载加密备份' : '已开始下载 JSON 配置', 'success', scope)
    } catch (error) {
      if (error instanceof ApiError && error.status === 401) return
      const text =
        error instanceof ApiError && error.status === 429
          ? '已有备份正在生成，请稍后重试。'
          : error instanceof ApiError && error.status === 403
            ? '当前账号无下载权限。'
            : '下载失败，请检查网络和服务状态后重试。'
      notice(text, 'error', scope)
    }
  }
  return (
    <Button
      type="button"
      variant="outline"
      aria-busy={busy}
      disabled={busy}
      id={id}
      onClick={() => void run(download)}
    >
      {busy ? <Spinner aria-hidden="true" /> : <Download />}
      {children}
    </Button>
  )
}
