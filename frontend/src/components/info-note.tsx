import { Info } from 'lucide-react'
import type { ReactNode } from 'react'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { cn } from '@/lib/utils'

export function InfoNote({
  children,
  className,
  role = 'note',
}: {
  children: ReactNode
  className?: string
  role?: 'status' | 'note'
}) {
  return (
    <Alert role={role} className={cn('border-primary/10 bg-accent text-accent-foreground', className)}>
      <Info aria-hidden="true" />
      <AlertDescription className="block min-w-0 wrap-anywhere text-inherit">{children}</AlertDescription>
    </Alert>
  )
}
