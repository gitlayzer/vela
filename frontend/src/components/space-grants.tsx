import { useState } from 'react'
import { Checkbox } from '@/components/ui/checkbox'
import { FieldError, FieldLegend, FieldSet } from '@/components/ui/field'
import { Label } from '@/components/ui/label'
import { useConsole } from '@/console'

// Users and application credentials share scope selection, never their role or login flow.
export function useSpaceGrants(owner: 'user' | 'token', prior: string[] = []) {
  const { catalog } = useConsole()
  const [missing, setMissing] = useState(false)
  const id = `${owner}Spaces`
  const errorId = owner === 'user' ? 'userSpacesError' : 'tokenScopesError'
  const selected = new Set(prior)
  // Preserve old grants on unrelated edits, but never grant a new archived space.
  const available = [...catalog.spaces, ...catalog.archived.filter((space) => selected.has(space.id))]
  function read(data: FormData) {
    const spaces = data.getAll('spaces').map(String)
    if (spaces.length) return spaces
    setMissing(true)
    requestAnimationFrame(() => document.querySelector<HTMLElement>(`#${id} [role=checkbox]`)?.focus())
  }
  const fields = (
    <FieldSet
      id={id}
      className="min-w-0 gap-0"
      aria-invalid={missing}
      aria-describedby={missing ? errorId : undefined}
    >
      <FieldLegend variant="label">命名空间（至少选择一个）</FieldLegend>
      <div className="mt-2 grid min-w-0 grid-cols-1 gap-2 sm:grid-cols-2">
        {available.map((space) => (
          <Label
            key={space.id}
            htmlFor={`${owner}Space-${space.id}`}
            className="min-w-0 cursor-pointer rounded-lg border p-3 leading-5 hover:bg-muted has-aria-checked:border-primary/50 has-aria-checked:bg-secondary"
          >
            <Checkbox
              id={`${owner}Space-${space.id}`}
              name="spaces"
              value={space.id}
              defaultChecked={selected.has(space.id)}
              onCheckedChange={(checked) => {
                if (checked) setMissing(false)
              }}
            />
            <span className="min-w-0 wrap-anywhere">
              {space.name}
              {space.archived && '（已归档）'}
              <code className="block text-xs font-normal text-muted-foreground">{space.id}</code>
            </span>
          </Label>
        ))}
      </div>
      {missing && (
        <FieldError id={errorId} className="mt-2">
          请至少选择一个命名空间。
        </FieldError>
      )}
    </FieldSet>
  )
  return { fields, read }
}
