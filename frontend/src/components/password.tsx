import { useEffect, useState } from 'react'
import { Eye, EyeOff, LockKeyhole } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Field, FieldLabel } from '@/components/ui/field'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'

export const passwordHelp = '请输入 12 至 128 个字符，首尾不能有空格。'
export function passwordIssue(current: string, password: string, confirm: string) {
  const length = Array.from(password).length
  if (!current) return { field: 'currentPassword', message: '请输入当前密码。' }
  if (length < 12 || length > 128 || password.trim() !== password)
    return { field: 'newPassword', message: passwordHelp }
  if (/\p{Cc}/u.test(password)) return { field: 'newPassword', message: '新密码不能包含控制字符。' }
  if (current === password) return { field: 'newPassword', message: '新密码不能与当前密码相同。' }
  if (password !== confirm) return { field: 'confirmPassword', message: '两次输入的新密码不一致。' }
}

const labels = {
  loginPassword: '密码',
  currentPassword: '当前密码',
  newPassword: '新密码',
  confirmPassword: '确认新密码',
}
export function PasswordField({
  id,
  busy,
  errorId,
}: {
  id: keyof typeof labels
  busy?: boolean
  errorId?: string
}) {
  const [visible, setVisible] = useState(false)
  useEffect(() => {
    if (busy) setVisible(false)
  }, [busy])
  const label = labels[id]
  const login = id === 'loginPassword'
  return (
    <Field className="min-w-0 gap-2">
      <FieldLabel htmlFor={id}>{label}</FieldLabel>
      <InputGroup className="h-11">
        <InputGroupAddon>
          <LockKeyhole aria-hidden="true" />
        </InputGroupAddon>
        <InputGroupInput
          id={id}
          name={login ? 'password' : id}
          type={visible ? 'text' : 'password'}
          placeholder={id === 'confirmPassword' ? '再次输入新密码' : `请输入${label}`}
          className="h-full"
          data-initial-focus={id === 'currentPassword' || undefined}
          autoCapitalize="none"
          spellCheck={false}
          autoComplete={login || id === 'currentPassword' ? 'current-password' : 'new-password'}
          disabled={busy}
          aria-required="true"
          aria-invalid={!!errorId}
          aria-describedby={errorId ?? (id === 'newPassword' ? 'passwordHelp' : undefined)}
        />
        <InputGroupAddon align="inline-end" className="pr-1">
          <Button
            variant="ghost"
            size="icon"
            type="button"
            disabled={busy}
            className="text-muted-foreground"
            aria-pressed={visible}
            aria-label={`${visible ? '隐藏' : '显示'}${label}`}
            onClick={() => setVisible(!visible)}
          >
            {visible ? <EyeOff /> : <Eye />}
          </Button>
        </InputGroupAddon>
      </InputGroup>
    </Field>
  )
}
