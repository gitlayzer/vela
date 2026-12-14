import { useLayoutEffect, useRef, useState, type ComponentProps, type ReactNode } from 'react'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { cn } from '@/lib/utils'

type ChoiceProps = Pick<
  ComponentProps<typeof SelectTrigger>,
  'id' | 'className' | 'size' | 'aria-label' | 'aria-describedby' | 'disabled'
> & {
  value: string
  options: readonly (readonly [string, string])[]
  onChange: (value: string) => void
  icon?: ReactNode
}

// Radix reserves the empty value for placeholders. Encode all options, including “全部”, bijectively.
export function Choice({ value, options, onChange, icon, disabled, className, ...trigger }: ChoiceProps) {
  const triggerRef = useRef<HTMLButtonElement>(null)
  const [open, setOpen] = useState(false)
  // The listbox lives in a separate portal. Keep its aria-hidden background out of the tab order too.
  useLayoutEffect(() => {
    if (!open) return
    const surface = triggerRef.current?.closest<HTMLElement>('[data-slot="sidebar-wrapper"], .surface')
    if (!surface || surface.inert) return
    surface.inert = true
    return () => {
      surface.inert = false
    }
  }, [open])
  const selected = options.find(([id]) => id === value)?.[1]
  return (
    <Select
      open={open}
      onOpenChange={setOpen}
      disabled={disabled}
      value={'v' + value}
      onValueChange={(v) => {
        if (v.startsWith('v')) onChange(v.slice(1))
      }}
    >
      <SelectTrigger
        ref={triggerRef}
        {...trigger}
        title={selected}
        className={cn(
          'min-w-0 max-w-full bg-background font-normal *:data-[slot=select-value]:block *:data-[slot=select-value]:min-w-0 *:data-[slot=select-value]:flex-1 *:data-[slot=select-value]:truncate *:data-[slot=select-value]:text-left',
          className,
        )}
      >
        {icon}
        <SelectValue placeholder="请选择" />
      </SelectTrigger>
      <SelectContent
        position="popper"
        align="start"
        collisionPadding={10}
        className="z-[60] max-h-[min(20rem,var(--radix-select-content-available-height))] max-w-[min(max(32rem,var(--radix-select-trigger-width)),calc(100vw-20px))]"
      >
        {options.map(([id, label]) => (
          <SelectItem
            key={id}
            value={'v' + id}
            textValue={label}
            data-value={id}
            className="min-h-9 cursor-pointer wrap-anywhere whitespace-normal data-[state=checked]:font-medium data-[state=checked]:text-primary"
          >
            {label}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}
