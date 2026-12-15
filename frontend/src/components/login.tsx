import { useEffect, type FormEventHandler } from 'react'
import { CircleAlert, CircleCheck, LoaderCircle, LockKeyhole, UserRound } from 'lucide-react'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Field, FieldGroup, FieldLabel } from '@/components/ui/field'
import { InputGroup, InputGroupAddon, InputGroupInput } from '@/components/ui/input-group'
import { PasswordField, passwordHelp } from '@/components/password'
import logo from '@/assets/vela.svg'
import panorama from '@/assets/horizon.svg'

export function Login({
  busy,
  clearError,
  issue,
  onSubmit,
  name,
  changing,
  askCurrent,
  changed,
  logout,
}: {
  busy: boolean
  clearError: () => void
  issue?: { field: string; message: string }
  onSubmit: FormEventHandler<HTMLFormElement>
  name: string
  changing: boolean
  askCurrent: boolean
  changed: boolean
  logout: () => void
}) {
  useEffect(() => {
    document.title = `Vela 星帆 - ${changing ? '首次登录修改密码' : '登录'}`
  }, [changing])
  useEffect(() => {
    if (busy) return
    const id = issue?.field || (askCurrent ? 'currentPassword' : changing ? 'newPassword' : name ? 'loginPassword' : 'loginName')
    if (issue || !document.querySelector('#authentication input:focus')) document.getElementById(id)?.focus()
  }, [issue, busy, changing, askCurrent, name])
  const errorFor = (field: string) => (issue?.field === field ? 'loginError' : undefined)
  return (
    <main className="grid min-h-dvh bg-background max-[879px]:grid-rows-[minmax(145px,30svh)_1fr] min-[880px]:grid-cols-[65%_35%]">
      <section
        className="relative isolate overflow-hidden bg-[#102b74] text-white"
        aria-label="Vela 星帆配置中心"
        id="presentation"
      >
        <img
          alt=""
          src={panorama}
          className="absolute inset-0 -z-10 size-full object-cover object-[55%_62%] min-[880px]:object-[58%_54%]"
        />
        <div className="absolute top-[7%] left-[7.5%] flex items-center gap-2.5 max-[879px]:top-6">
          <img src={logo} alt="" width="38" height="38" className="brightness-0 invert" />
          <span className="text-[30px] leading-none font-semibold tracking-[-.045em]">Vela</span>
          <span className="ml-1 border-l border-white/40 pl-3 text-lg font-medium tracking-[.12em]">星帆</span>
        </div>
        <div className="absolute top-[25%] left-[7.5%] hidden min-[880px]:block">
          <h2 className="text-[clamp(2rem,3.65vw,4.8rem)] font-semibold tracking-[.035em]">配置中心</h2>
          <p className="mt-3 text-[clamp(14px,1.12vw,21px)] text-blue-50">管理应用配置，追踪每一次发布。</p>
        </div>
      </section>
      <section
        id="authentication"
        aria-labelledby="loginTitle"
        className="flex min-w-0 items-center justify-center px-[clamp(26px,3.6vw,92px)] py-12 max-[879px]:items-start max-[879px]:pt-[clamp(30px,8svh,76px)]"
      >
        <form
          noValidate
          className="w-full max-w-[390px]"
          onSubmit={onSubmit}
          onChange={() => {
            if (issue || changed) clearError()
          }}
          aria-busy={busy}
        >
          <h1 id="loginTitle" className="text-[clamp(26px,2vw,36px)] tracking-tight">
            {changing ? '设置新密码' : '登录 Vela'}
          </h1>
          <p className="mt-2 mb-7 leading-relaxed wrap-anywhere text-muted-foreground">
            {changing ? `${name}，首次使用临时密码登录，请先设置新密码。` : '使用账号和密码访问配置中心。'}
          </p>
          <FieldGroup className="gap-5">
            {changed && (
              <Alert role="status" className="border-primary/20 bg-secondary">
                <CircleCheck />
                <AlertDescription className="text-foreground">密码已更新，请使用新密码登录。</AlertDescription>
              </Alert>
            )}
            {changing ? (
              <>
                {askCurrent && <PasswordField id="currentPassword" busy={busy} errorId={errorFor('currentPassword')} />}
                <div className="space-y-2">
                  <PasswordField id="newPassword" busy={busy} errorId={errorFor('newPassword')} />
                  <p className="help" id="passwordHelp">
                    {passwordHelp}
                  </p>
                </div>
                <PasswordField id="confirmPassword" busy={busy} errorId={errorFor('confirmPassword')} />
              </>
            ) : (
              <>
                <Field className="min-w-0 gap-2">
                  <FieldLabel htmlFor="loginName">用户名</FieldLabel>
                  <InputGroup className="h-11">
                    <InputGroupAddon>
                      <UserRound aria-hidden="true" />
                    </InputGroupAddon>
                    <InputGroupInput
                      id="loginName"
                      name="name"
                      defaultValue={name}
                      placeholder="请输入用户名"
                      className="h-full"
                      autoCapitalize="none"
                      spellCheck={false}
                      autoComplete="username"
                      disabled={busy}
                      required
                      aria-invalid={!!errorFor('loginName')}
                      aria-describedby={errorFor('loginName')}
                    />
                  </InputGroup>
                </Field>
                <PasswordField id="loginPassword" busy={busy} errorId={errorFor('loginPassword')} />
              </>
            )}
            {issue && (
              <Alert id="loginError" variant="destructive">
                <CircleAlert />
                <AlertDescription>{issue.message}</AlertDescription>
              </Alert>
            )}
            <Button type="submit" disabled={busy} className="h-12 w-full text-[15px]">
              {busy && <LoaderCircle className="motion-safe:animate-spin" />}
              {changing ? (busy ? '正在更新…' : '修改密码并重新登录') : busy ? '正在登录…' : '登录'}
            </Button>
          </FieldGroup>
          {changing ? (
            <Button className="mt-3 w-full" variant="ghost" type="button" disabled={busy} onClick={logout}>
              返回登录
            </Button>
          ) : (
            <p className="mt-6 flex items-start gap-2 text-[13px] leading-relaxed text-muted-foreground">
              <LockKeyhole className="mt-0.5 size-4 shrink-0" />
              会话有效期内可刷新或新开标签页，使用后请退出登录。
            </p>
          )}
        </form>
      </section>
    </main>
  )
}
