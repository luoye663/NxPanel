import { Alert, Button, Center, Loader, Stack, Text } from '@mantine/core'
import { useReducedMotion } from '@mantine/hooks'
import { Suspense, lazy, type ReactNode } from 'react'
import { createBrowserRouter, Navigate, Outlet } from 'react-router-dom'
import { ProtectedRoute, useAuth } from '@/auth/AuthProvider'
import { gatePath, hasGatePath } from '@/api/gate'
import { LoginLayout } from '@/components/layout/LoginLayout'
import { BasicLayout, getActiveMenuItem } from '@/components/layout/BasicLayout'

const LoginPage = lazy(() => import('@/pages/LoginPage').then((module) => ({ default: module.LoginPage })))
const SetupPage = lazy(() => import('@/pages/SetupPage').then((module) => ({ default: module.SetupPage })))
const TwoFASetupPage = lazy(() => import('@/pages/TwoFASetupPage').then((module) => ({ default: module.TwoFASetupPage })))
const DashboardPage = lazy(() => import('@/pages/DashboardPage').then((module) => ({ default: module.DashboardPage })))
const LogsPage = lazy(() => import('@/pages/LogsPage').then((module) => ({ default: module.LogsPage })))
const SitesPage = lazy(() => import('@/pages/SitesPage').then((module) => ({ default: module.SitesPage })))
const NginxPage = lazy(() => import('@/pages/NginxPage').then((module) => ({ default: module.NginxPage })))
const PanelSettingsPage = lazy(() => import('@/pages/PanelSettingsPage').then((module) => ({ default: module.PanelSettingsPage })))
const FileManagerPage = lazy(() => import('@/pages/FileManagerPage').then((module) => ({ default: module.FileManagerPage })))
const SiteAccessAnalysisPage = lazy(() => import('@/pages/SiteAccessAnalysisPage').then((module) => ({ default: module.SiteAccessAnalysisPage })))
const SiteBackupPage = lazy(() => import('@/pages/SiteBackupPage').then((module) => ({ default: module.SiteBackupPage })))
const ScheduledTasksPage = lazy(() => import('@/pages/ScheduledTasksPage').then((module) => ({ default: module.ScheduledTasksPage })))

export const router = createBrowserRouter([
  ...(hasGatePath ? [{
    element: <LoginLayout />,
    children: [
      {
        path: gatePath,
        element: <GateEntry setup={withPageSuspense(<SetupPage />)} login={withPageSuspense(<LoginPage />)} />,
      },
    ],
  }] : []),
  {
    element: <ProtectedRoute><BasicLayout /></ProtectedRoute>,
    children: [
      panelPage('/', <DashboardPage />),
      panelPage('/sites', <SitesPage />),
      panelPage('/sites/analysis', <SiteAccessAnalysisPage />, '访问分析'),
      panelPage('/sites/backups', <SiteBackupPage />, '备份管理'),
      panelPage('/sites/:siteId/analysis', <SiteAccessAnalysisPage />, '访问分析'),
      panelPage('/sites/:siteId/backups', <SiteBackupPage />, '备份管理'),
      panelPage('/files', <FileManagerPage />),
      panelPage('/nginx', <NginxPage />),
      panelPage('/scheduled-tasks', <ScheduledTasksPage />),
      panelPage('/logs', <LogsPage />),
      panelPage('/panel-settings', <PanelSettingsPage />),
      panelPage('/twofa-setup', <TwoFASetupPage />, '两步验证设置'),
      {
        path: '/operations',
        element: <Navigate to="/logs" replace />,
      },
    ],
  },
  {
    path: '*',
    element: hasGatePath ? <Navigate to="/" replace /> : <MissingGatePath />,
  },
])

export function RouteOutlet() {
  return <Outlet />
}

function panelPage(path: string, page: ReactNode, label = getActiveMenuItem(path)?.label) {
  return {
    path,
    element: withPageSuspense(page, label),
    errorElement: <PageLoadError />,
  }
}

function withPageSuspense(children: ReactNode, label?: string) {
  // 切换页面时重建 Suspense 边界，避免过渡期间一直保留旧页面。同一页面切换站点时复用边界。
  return <Suspense key={label} fallback={<PageLoader label={label} />}>{children}</Suspense>
}

function GateEntry({ setup, login }: { setup: ReactNode; login: ReactNode }) {
  const auth = useAuth()
  if (!auth.initialized) return <PageLoader />
  if (auth.authenticated) return <Navigate to="/" replace />
  // 同一个隐藏入口根据初始化状态显示 Setup 或 Login，避免暴露固定 /setup 与 /login。
  if (auth.needsSetup) return setup
  return login
}

function PageLoader({ label }: { label?: string }) {
  const reduceMotion = useReducedMotion()
  return (
    <Center mih={320}>
      <Stack align="center" gap="sm" role="status">
        {!reduceMotion && <Loader size="sm" aria-hidden="true" />}
        <Text size="sm" c="dimmed">{label ? `正在加载${label}…` : '页面加载中...'}</Text>
      </Stack>
    </Center>
  )
}

function PageLoadError() {
  return (
    <Center mih={320}>
      <Stack align="center" gap="sm">
        <Text role="alert" c="red">页面加载失败，请检查网络后重试</Text>
        <Button variant="light" onClick={() => window.location.reload()}>刷新重试</Button>
      </Stack>
    </Center>
  )
}

function MissingGatePath() {
  return (
    <Center h="100vh" p="md">
      <Alert color="red" title="缺少隐藏登录路径">
        生产环境请从后端入口访问页面；Vite 开发环境请设置 VITE_NX_GATE_PATH 为后端日志中的 login_path 后重启前端开发服务器。
      </Alert>
    </Center>
  )
}
