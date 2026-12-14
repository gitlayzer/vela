import { useState } from 'react'
import { Check, ChevronsUpDown, Package, Plus, Settings2 } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Command, CommandEmpty, CommandInput, CommandItem, CommandList } from '@/components/ui/command'
import { useConsole } from '@/console'

export function NamespacePicker() {
  const { view, catalog, space, navigate, open, admin } = useConsole()
  const [expanded, setExpanded] = useState(false)
  return (
    <div className="flex min-w-0 items-center gap-3">
      <span className="hidden shrink-0 text-[13px] text-muted-foreground sm:inline">命名空间</span>
      <Popover open={expanded} onOpenChange={setExpanded}>
        <PopoverTrigger asChild>
          <Button
            id="namespacePicker"
            variant="outline"
            aria-label={`切换命名空间，当前为${space ? `${space.name} / ${space.id}` : '无可用空间'}`}
            title={space && `${space.name} / ${space.id}`}
            className="min-w-0 max-w-full gap-2 px-2 shadow-none sm:max-w-[35vw] sm:px-3"
          >
            <Package className="hidden text-primary min-[375px]:block" />
            <span className="truncate" id="spaceName">
              {space?.name ?? '无可用空间'}
            </span>
            {space && (
              <code
                id="spaceId"
                className="max-w-[37%] shrink-0 sm:max-w-[15vw] truncate rounded bg-muted px-1.5 py-0.5 text-[11px] text-muted-foreground"
              >
                {space.id}
              </code>
            )}
            <ChevronsUpDown className="text-muted-foreground" />
          </Button>
        </PopoverTrigger>
        <PopoverContent
          align="start"
          collisionPadding={10}
          id="spaces"
          aria-label="切换命名空间"
          className="w-[min(350px,calc(100vw-20px))] p-0"
          onCloseAutoFocus={(e) => {
            if (document.querySelector('.surface')) e.preventDefault()
          }}
        >
          <Command label="命名空间" className="h-auto">
            <CommandInput placeholder="搜索空间名称或 ID" aria-label="搜索空间名称或 ID" />
            <CommandList className="max-h-[min(310px,42dvh)] p-1">
              <CommandEmpty>没有匹配的命名空间</CommandEmpty>
              {catalog.spaces.map((n) => (
                <CommandItem
                  key={n.id}
                  value={n.id}
                  keywords={[n.name]}
                  data-ns={n.id}
                  onSelect={() => {
                    setExpanded(false)
                    if (n.id !== space?.id) navigate(view, n.id)
                  }}
                  className="cursor-pointer gap-3 px-3 py-2"
                >
                  <div className="min-w-0 flex-1 [overflow-wrap:anywhere]">
                    <div className="font-medium">{n.name}</div>
                    <code className="text-xs text-muted-foreground">{n.id}</code>
                  </div>
                  {n.id === space?.id && <Check className="text-primary" aria-label="当前空间" />}
                </CommandItem>
              ))}
            </CommandList>
          </Command>
          {admin && (
            <div className="flex justify-between border-t p-1.5">
              <Button
                id="newSpace"
                variant="ghost"
                size="sm"
                onClick={() => {
                  setExpanded(false)
                  open({ kind: 'newSpace' })
                }}
              >
                <Plus />
                新建命名空间
              </Button>
              <Button
                variant="ghost"
                size="sm"
                onClick={() => {
                  setExpanded(false)
                  navigate('spaces')
                }}
              >
                <Settings2 />
                空间管理
              </Button>
            </div>
          )}
        </PopoverContent>
      </Popover>
    </div>
  )
}
