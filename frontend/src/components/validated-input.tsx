import { useId, useState, type ComponentProps } from 'react'
import { FieldError } from '@/components/ui/field'
import { Input } from '@/components/ui/input'

// Keep native constraint checking and submission semantics, but replace browser validation bubbles.
export function ValidatedInput({
  issue,
  onChange,
  ...props
}: ComponentProps<typeof Input> & { issue: string }) {
  const [invalid, setInvalid] = useState(false)
  const id = useId()
  const describedBy = [props['aria-describedby'], invalid && id].filter(Boolean).join(' ') || undefined
  return (
    <>
      <Input
        {...props}
        pattern={props.pattern ?? (props.required && props.type !== 'file' ? '.*\\S.*' : undefined)}
        aria-invalid={invalid || undefined}
        aria-describedby={describedBy}
        onInvalid={(event) => {
          event.preventDefault()
          setInvalid(true)
          const input = event.currentTarget
          if (input.form?.querySelector(':invalid') === input) input.focus()
        }}
        onChange={(event) => {
          if (invalid) setInvalid(!event.currentTarget.validity.valid)
          onChange?.(event)
        }}
      />
      {invalid && <FieldError id={id}>{issue}</FieldError>}
    </>
  )
}
