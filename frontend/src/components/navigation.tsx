import {
  BookOpen,
  ClipboardCheck,
  History,
  Layers3,
  LogOut,
  Package,
  RefreshCw,
  ShieldUser,
  ShieldCheck,
  SlidersHorizontal,
  Trash2,
  UserRound,
  UsersRound,
  UserRoundCog,
} from 'lucide-react'
import { useConsole, views, globalView, type View } from '@/console'
import { roles } from '@/lib/model'
import { Button } from '@/components/ui/button'
import { Separator } from '@/components/ui/separator'
import { Avatar, AvatarFallback } from '@/components/ui/avatar'
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarTrigger,
  useSidebar,
} from '@/components/ui/sidebar'
import { NamespacePicker } from '@/components/namespace-picker'

const icons = {
  configs: Layers3,
  audit: History,
  approvals: ClipboardCheck,
  trash: Trash2,
  spaces: Package,
  users: UsersRound,
  account: UserRoundCog,
  security: ShieldCheck,
  tokens: ShieldUser,
  ops: SlidersHorizontal,
  guide: BookOpen,
}
const ids: Partial<Record<View, string>> = {
  spaces: 'manageSpaces',
  tokens: 'access',
  ops: 'ops',
  approvals: 'approvals',
  guide: 'guide',
}

export function Navigation() {
  const { admin, view, navigate, catalog } = useConsole()
  const auditOnly = catalog.principal.role === 'auditor'
  const { setOpenMobile, open, isMobile } = useSidebar()
  function item(key: View) {
    const Icon = icons[key]
    return (
      <SidebarMenuItem key={key}>
        <SidebarMenuButton
          id={ids[key]}
          data-view={key}
          isActive={key === view}
          aria-current={key === view ? 'page' : undefined}
          onClick={() => {
            setOpenMobile(false)
            navigate(key)
          }}
          className="h-10 gap-3 px-3 data-[active=true]:font-semibold [&>svg]:size-[18px]"
        >
          <Icon />
          <span>{views[key]}</span>
        </SidebarMenuButton>
      </SidebarMenuItem>
    )
  }
  return (
    <Sidebar>
      <nav id="rail" aria-label="主导航" className="flex h-full min-h-0 flex-col" inert={!isMobile && !open}>
        <SidebarHeader className="h-16 shrink-0 flex-row items-center gap-3 px-7 whitespace-nowrap">
          <strong className="text-[26px] font-bold tracking-[-0.05em] text-primary">Vela</strong>
          <span className="text-[13px] font-medium text-muted-foreground">配置中心</span>
        </SidebarHeader>
        <SidebarContent className="gap-2 px-2 pt-2">
          {!auditOnly && (
            <SidebarGroup>
              <SidebarGroupLabel className="mb-1 px-3 text-muted-foreground">配置管理</SidebarGroupLabel>
              <SidebarMenu className="gap-1">
                {item('configs')}
                {item('audit')}
                {item('approvals')}
                {item('trash')}
              </SidebarMenu>
            </SidebarGroup>
          )}
          <SidebarGroup role="group" aria-labelledby="securityGroup">
            <SidebarGroupLabel id="securityGroup" className="mb-1 px-3 text-muted-foreground">
              管理与安全
            </SidebarGroupLabel>
            <SidebarMenu className="gap-1">
              {admin && (
                <>
                  {item('spaces')}
                  {item('users')}
                  {item('tokens')}
                  {item('ops')}
                </>
              )}
              {item('security')}
              {item('account')}
            </SidebarMenu>
          </SidebarGroup>
        </SidebarContent>
        {!auditOnly && (
          <SidebarFooter className="shrink-0 border-t px-4 py-3">
            <SidebarMenu>{item('guide')}</SidebarMenu>
          </SidebarFooter>
        )}
      </nav>
    </Sidebar>
  )
}

export function WorkspaceHeader({
  refresh,
  refreshing,
  logout,
}: {
  refresh: () => void
  refreshing: boolean
  logout: () => void
}) {
  const {
    catalog: { principal: me },
    navigate,
    view,
  } = useConsole()
  const { isMobile, open } = useSidebar()
  return (
    <header className="flex h-14 min-w-0 shrink-0 items-center gap-1.5 border-b bg-background px-2 sm:h-16 sm:gap-3 sm:px-(--gutter)">
      <SidebarTrigger
        id={isMobile ? 'menu' : 'collapse'}
        className="size-8 shrink-0 text-muted-foreground"
        aria-label={isMobile ? '打开菜单' : open ? '收起侧栏' : '展开侧栏'}
      />
      <Separator orientation="vertical" className="mr-1 hidden data-[orientation=vertical]:h-5 sm:block" />
      {globalView(view) ? (
        <span className="flex items-center gap-2 truncate text-[13px] text-muted-foreground">
          <SlidersHorizontal className="size-4" />
          {view === 'account' || view === 'security' ? views[view] : '全局管理'}
        </span>
      ) : (
        <NamespacePicker key={view} />
      )}
      <div className="ml-auto flex shrink-0 items-center gap-0.5 sm:gap-2">
        <Button
          id="refresh"
          variant="ghost"
          size="icon-sm"
          title="刷新数据"
          aria-label="刷新数据"
          disabled={refreshing}
          onClick={refresh}
        >
          <RefreshCw className={refreshing ? 'animate-spin' : ''} />
        </Button>
        <Separator orientation="vertical" className="mx-1 hidden data-[orientation=vertical]:h-5 sm:block" />
        <Button
          type="button"
          variant="ghost"
          className="hidden h-10 items-center gap-2 px-1 sm:flex"
          title={`${me.name} / ${roles[me.role]}`}
          aria-label={`${me.name}，${roles[me.role]}，打开个人设置`}
          onClick={() => navigate('account')}
        >
          <Avatar className="size-8">
            <AvatarFallback className="bg-secondary text-primary">
              <UserRound className="size-4" />
            </AvatarFallback>
          </Avatar>
          <span id="identity" className="max-w-[13vw] truncate text-[13px] font-medium">
            {me.name}
          </span>
        </Button>
        <Button
          id="logout"
          variant="ghost"
          size="icon-sm"
          title="退出登录"
          aria-label="退出登录"
          onClick={logout}
        >
          <LogOut />
        </Button>
      </div>
    </header>
  )
}
