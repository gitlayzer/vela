import { useState } from 'react'
import { CalendarDays } from 'lucide-react'
import { format, addDays, startOfDay } from 'date-fns'
import { zhCN } from 'date-fns/locale/zh-CN'
import { Calendar } from '@/components/ui/calendar'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Field, FieldLabel, FieldDescription } from '@/components/ui/field'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Choice } from '@/components/choice'

function units(n: number) {
  return Array.from({ length: n }, (_, i) => {
    const s = String(i).padStart(2, '0')
    return [s, s] as const
  })
}
const hours = units(24),
  minutes = units(60)
const localPattern = "yyyy-MM-dd'T'HH:mm"

export function expiryISO(local: string | undefined) {
  if (!local) return undefined
  const date = new Date(local)
  // The local clock can jump forward for daylight saving time. Reject silently normalized input.
  if (!Number.isFinite(date.getTime()) || format(date, localPattern) !== local)
    throw new Error('该本地时间不存在，请重新选择。')
  if (date.getTime() <= Date.now()) throw new Error('到期时间必须晚于当前时间。')
  return date.toISOString()
}

export function TokenExpiry({
  value,
  onChange,
}: {
  value: string | undefined
  onChange: (v: string | undefined) => void
}) {
  const [expanded, setExpanded] = useState(false)
  const [saved, setSaved] = useState(value ?? defaultExpiry())
  const [day, time] = (value ?? saved).split('T')
  const [hour, minute] = time.split(':')
  const date = new Date(day + 'T12:00')
  return (
    <Field className="gap-2">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <FieldLabel htmlFor="tokenExpires">到期时间（本地时间）</FieldLabel>
        <FieldLabel className="cursor-pointer gap-2 font-normal" htmlFor="tokenPermanent">
          <Checkbox
            id="tokenPermanent"
            checked={!value}
            onCheckedChange={(checked) => {
              if (checked && value) setSaved(value)
              onChange(checked ? undefined : saved)
            }}
          />
          长期有效
        </FieldLabel>
      </div>
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <Popover open={expanded} onOpenChange={setExpanded}>
          <PopoverTrigger asChild>
            <Button
              type="button"
              id="tokenExpires"
              variant="outline"
              disabled={!value}
              aria-describedby="tokenExpiryHelp"
              className="flex-auto justify-start font-normal tabular-nums"
            >
              <CalendarDays />
              {value ? day : '长期有效'}
            </Button>
          </PopoverTrigger>
          <PopoverContent
            aria-label="选择到期日期"
            align="start"
            collisionPadding={8}
            onOpenAutoFocus={(event) => {
              // Popover normally focuses the previous-month button before the date grid.
              const day = (event.target as HTMLElement).querySelector<HTMLButtonElement>(
                'button[data-day][tabindex="0"]',
              )
              if (day) {
                event.preventDefault()
                day.focus()
              }
            }}
            className="z-[60] max-h-[var(--radix-popover-content-available-height)] w-auto overflow-y-auto p-0"
          >
            <Calendar
              mode="single"
              locale={zhCN}
              labels={{
                labelNav: () => '切换月份',
                labelPrevious: () => '上个月',
                labelNext: () => '下个月',
                labelDayButton: (day, modifiers) =>
                  [
                    format(day, 'yyyy年M月d日 EEEE', { locale: zhCN }),
                    modifiers.today && '今天',
                    modifiers.selected && '已选中',
                  ]
                    .filter(Boolean)
                    .join('，'),
              }}
              required
              autoFocus
              selected={date}
              defaultMonth={date}
              startMonth={startOfDay(new Date())}
              disabled={{ before: startOfDay(new Date()) }}
              onSelect={(next) => {
                onChange(format(next, 'yyyy-MM-dd') + 'T' + time)
                setExpanded(false)
              }}
            />
          </PopoverContent>
        </Popover>
        <div className="flex items-center gap-1 tabular-nums">
          <Choice
            aria-label="到期小时"
            id="tokenHour"
            options={hours}
            value={hour}
            disabled={!value}
            onChange={(h) => onChange(`${day}T${h}:${minute}`)}
          />
          <span aria-hidden="true">:</span>
          <Choice
            aria-label="到期分钟"
            id="tokenMinute"
            options={minutes}
            value={minute}
            disabled={!value}
            onChange={(m) => onChange(`${day}T${hour}:${m}`)}
          />
        </div>
      </div>
      <FieldDescription id="tokenExpiryHelp" className="text-xs">
        {value ? '默认 30 天，使用本机时区。' : '长期令牌不会自动失效，需手动撤销。'}
      </FieldDescription>
    </Field>
  )
}
export function defaultExpiry() {
  return format(addDays(new Date(), 30), localPattern)
}
