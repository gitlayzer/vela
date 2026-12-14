import { Children, cloneElement, isValidElement, type ReactNode } from 'react'
import { Inbox } from 'lucide-react'
import { Card } from '@/components/ui/card'
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty'
import { Table, TableBody, TableHead, TableHeader, TableRow } from '@/components/ui/table'

export function PageHeading({
  title,
  description,
  actions,
  badge,
}: {
  title: ReactNode
  description?: ReactNode
  actions?: ReactNode
  badge?: ReactNode
}) {
  return (
    <div className="titlebar">
      <div className="min-w-0">
        <div className="flex flex-wrap items-center gap-3">
          <h1>{title}</h1>
          {badge}
        </div>
        {description && <p className="help mt-1.5">{description}</p>}
      </div>
      {actions && <div className="toolbar">{actions}</div>}
    </div>
  )
}

export function PageTable({
  id,
  headers,
  children,
}: {
  id?: string
  headers: string[]
  children: ReactNode
}) {
  return (
    <Card id={id} className="management-table min-w-0 gap-0 overflow-hidden py-0 shadow-none">
      <Table className="[&_td]:px-4 [&_td]:py-4 [&_td:last-child]:text-right [&_th]:px-4 [&_th:last-child]:text-right">
        <TableHeader>
          <TableRow className="bg-muted/70 hover:bg-muted/70">
            {headers.map((label, i) => (
              <TableHead key={i} scope="col" className="h-11 text-[13px] text-muted-foreground">
                {label}
              </TableHead>
            ))}
          </TableRow>
        </TableHeader>
        <TableBody>
          {Children.map(children, row => {
            if (!isValidElement<{children: ReactNode}>(row)) return row
            // Keep a single set of controls and expose each column title beside
            // its value when a narrow container stacks the table cells.
            return cloneElement(row, {}, Children.map(row.props.children, (cell, i) =>
              isValidElement<{'data-label'?: string}>(cell) ? cloneElement(cell, {'data-label': headers[i]}) : cell
            ))
          })}
        </TableBody>
      </Table>
    </Card>
  )
}

export function EmptyState({
  title,
  description,
  icon,
  children,
}: {
  title: ReactNode
  description?: ReactNode
  icon?: ReactNode
  children?: ReactNode
}) {
  return (
    <Empty className="min-h-64 gap-5 rounded-xl border-solid bg-card py-14">
      <EmptyHeader>
        <EmptyMedia variant="icon" className="size-12 bg-secondary text-primary [&_svg]:size-6">
          {icon ?? <Inbox />}
        </EmptyMedia>
        <EmptyTitle className="text-base font-semibold">{title}</EmptyTitle>
        {description && <EmptyDescription className="text-[13px]">{description}</EmptyDescription>}
      </EmptyHeader>
      {children}
    </Empty>
  )
}
