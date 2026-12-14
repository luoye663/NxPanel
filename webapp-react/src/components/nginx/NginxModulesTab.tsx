import { Alert, Anchor, Badge, Button, Group, Loader, Modal, Select, Stack, Text } from '@mantine/core'
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'
import { geoAccessKeys } from '@/api/geoAccess'
import { getNginxModuleJob, getNginxModulePreflight, getNginxModuleReleases, getNginxModules, installNginxModule, requestNginxModuleBuild, switchNginxModule, uninstallNginxModule } from '@/api/nginx'
import type { NginxModule, NginxModuleJob } from '@/api/nginx'
import { ErrorAlert } from '@/components/common/ErrorAlert'
import { SectionCard } from '@/components/common/SectionCard'
import { confirmDanger } from '@/utils/confirm'
import { notifySuccess } from '@/utils/notify'

const modulesKey = ['nginx', 'modules'] as const
type ModuleListing = Awaited<ReturnType<typeof getNginxModules>>
const labels: Record<NginxModule['state'], string> = {
  available: '可选版本', enabled: '已启用', configured: '已配置，未确认加载', unavailable: '不可安装',
  busy: '正在检查', drifted: '版本已变化', needs_attention: '需人工检查',
}

export function NginxModulesTab() {
  const client = useQueryClient()
  const [jobID, setJobID] = useState<string>()
  const [installModule, setInstallModule] = useState<NginxModule>()
  const handledJob = useRef<string>(undefined)
  const list = useQuery({ queryKey: modulesKey, queryFn: () => getNginxModules(), retry: false, staleTime: 0,
    refetchOnWindowFocus: false,
    refetchInterval: (query) => query.state.data?.busy ? 2_000 : false })
  const refresh = useMutation({ mutationFn: () => getNginxModules(true), onSuccess: (result) => client.setQueryData(modulesKey, result) })
  const latest = list.data?.latest_job
  const latestPendingID = latest?.state === 'pending' && latest.id !== handledJob.current ? latest.id : undefined
  const currentID = jobID ?? latestPendingID
  const job = useQuery({
    queryKey: ['nginx', 'module-job', currentID], queryFn: () => getNginxModuleJob(currentID!), enabled: !!currentID,
    refetchInterval: (query) => query.state.status !== 'error' && (!query.state.data || query.state.data.state === 'pending') ? 1_500 : false,
  })
  const current = job.data ?? (currentID || latest?.state !== 'pending' ? latest : undefined)
  const moduleName = list.data?.modules.find((module) => module.id === current?.module_id)?.name || current?.module_id
  const operation = current ? { install: '安装', switch: '切换版本', uninstall: '卸载' }[current.action] : '操作'
  const pending = !!currentID && (!job.data || job.data.state === 'pending')
  const change = useMutation({
    mutationFn: ({ id, tag, confirmation, action }: { id: string; tag?: string; confirmation: string; action: NginxModuleJob['action'] }) => {
      if (action === 'uninstall') return uninstallNginxModule(id, confirmation)
      if (!tag) throw new Error('请选择目标版本')
      return action === 'switch' ? switchNginxModule(id, tag, confirmation) : installNginxModule(id, tag, confirmation)
    },
    onSuccess: (result) => {
      setInstallModule(undefined)
      client.setQueryData<ModuleListing>(modulesKey, (listing) => listing && { ...listing, latest_job: result })
      setJobID(result.id)
    },
  })

  useEffect(() => {
    if (latestPendingID) setJobID((previous) => previous ?? latestPendingID)
  }, [latestPendingID])

  useEffect(() => {
    const completed = job.data
    if (!completed || completed.state === 'pending' || handledJob.current === completed.id) return
    handledJob.current = completed.id
    if (completed.state === 'success') notifySuccess({ message: `${moduleName} ${operation}成功。` })
    client.setQueryData<ModuleListing>(modulesKey, (listing) => listing?.latest_job?.id === completed.id
      ? { ...listing, latest_job: completed } : listing)
    setJobID((previous) => previous === completed.id ? undefined : previous)
    void client.invalidateQueries({ queryKey: modulesKey })
    void client.invalidateQueries({ queryKey: geoAccessKeys.status })
    if (completed.action === 'switch') {
      void client.invalidateQueries({ queryKey: ['nginx', 'runtime'] })
      void client.invalidateQueries({ queryKey: ['system', 'overview'] })
    }
  }, [client, job.data, moduleName, operation])

  function confirmUninstall(module: NginxModule) {
    const confirmation = module.uninstall_confirmation
    if (!confirmation) return
    confirmDanger({
      title: `卸载 ${module.name}`, confirmLabel: '卸载',
      message: `将移除 ${module.name} 的模块加载配置并平滑重载 Nginx。若 Nginx 配置仍依赖该模块，卸载会被拒绝。${module.id === 'geoip2' ? 'MMDB 和规则数据会保留。' : ''}`,
      onConfirm: async () => { await change.mutateAsync({ id: module.id, confirmation, action: 'uninstall' }) },
    })
  }

  const changing = !!pending || change.isPending || list.isFetching || refresh.isPending || !!list.data?.busy || refresh.isError

  return (
    <Stack gap="md">
      <Group justify="space-between">
        <Text size="sm" c="dimmed">{list.data?.test_feed ? '当前使用本地测试源，仅用于联调。' : '正式模块由构建服务编译并签名；Agent 验签后以声明式流程加载，不执行远程脚本。'}</Text>
        <Button variant="default" size="xs" loading={list.isFetching || refresh.isPending} onClick={() => refresh.mutate()}>刷新在线目录</Button>
      </Group>
      {list.isLoading ? <Loader size="sm" /> : null}
      {list.isError ? <ErrorAlert error={list.error} title="加载模块列表失败" /> : null}
      {refresh.isError ? <ErrorAlert error={refresh.error} title="刷新模块列表失败" /> : null}
      {list.data?.feed_state === 'stale' || list.data?.feed_state === 'error' ? <Alert color="yellow" title={list.data.feed_state === 'stale' ? '刷新失败，在线条目仅供查看' : '在线目录不可用'}>{list.data.feed_message}</Alert> : null}
      {list.data?.busy && !pending ? <Alert>模块操作或 Nginx 配置检查正在进行。</Alert> : null}
      {list.data?.feed_state === 'online' && !list.data.busy && list.data.modules.length === 0 ? <Text size="sm" c="dimmed">当前目录没有可展示的模块。</Text> : null}
      {job.isError ? <><ErrorAlert error={job.error} title="查询模块任务失败" /><Group><Button size="xs" variant="default" onClick={() => void job.refetch()}>重新查询任务</Button></Group></> : null}
      {pending ? <Alert title={`正在${operation}${moduleName ? ` ${moduleName}` : '模块'}`}>{current?.action === 'switch' ? '正在验证目标模块、检查配置或等待 Nginx 重启。' : '正在检查依赖、验证配置或等待 Nginx 新 worker 接管。'}可以离开此页，返回后继续查看。</Alert> : null}
      {!pending && (current?.state === 'failed' || current?.state === 'needs_attention') ?
        <Alert color={current.state === 'needs_attention' ? 'yellow' : 'red'} title={`${moduleName || '模块'}：${current.state === 'needs_attention' ? '结果需人工检查' : `${operation}未完成`}`}>{current.message}</Alert> : null}
      {!pending && current?.state !== 'success' && current?.script_detail ? <Text size="xs" c="dimmed" style={{ overflowWrap: 'anywhere' }}>{current.script_detail}</Text> : null}
      {list.data?.modules.map((module) => (
        <SectionCard key={module.id} title={module.name}>
          <Stack gap="sm">
            {module.description ? <Text size="sm">{module.description}</Text> : null}
            {module.repository && !list.data?.test_feed ? <Anchor size="sm" href={`https://github.com/${module.repository}`} target="_blank" rel="noreferrer">{module.repository}</Anchor> : null}
            <Group gap="xs">
              <Badge color={module.state === 'enabled' ? 'green' : 'blue'}>{labels[module.state]}</Badge>
              {module.state !== 'busy' ? <Badge variant="outline" color="gray">{module.present ? '模块已存在' : '未检测到模块文件'}</Badge> : null}
            </Group>
            {module.runtime ? <Text size="sm" c="dimmed">{module.runtime}{module.version ? ` · 当前版本 ${module.version}` : ''}</Text> : null}
            {module.reason ? <Text size="sm" style={{ overflowWrap: 'anywhere' }}>{module.reason}</Text> : null}
            {module.action || module.uninstall_confirmation ? (
              <Group gap="xs">
                {module.action ? <Button disabled={changing} onClick={() => { change.reset(); setInstallModule(module) }}>
                  {module.action === 'switch' ? '切换版本' : '安装'}
                </Button> : null}
                {module.uninstall_confirmation ? <Button variant="subtle" color="red" disabled={changing} onClick={() => confirmUninstall(module)}>卸载</Button> : null}
              </Group>
            ) : null}
          </Stack>
        </SectionCard>
      ))}
      {installModule ? <ModuleInstallDialog key={installModule.id} module={installModule} testFeed={!!list.data?.test_feed} busy={changing} submitting={change.isPending}
        error={change.error} onClose={() => setInstallModule(undefined)}
        onInstall={(tag, confirmation) => change.mutate({ id: installModule.id, tag, confirmation, action: installModule.action === 'switch' ? 'switch' : 'install' })} /> : null}
    </Stack>
  )
}

function formatModuleBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return ''
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KiB`
  return `${(bytes / (1024 * 1024)).toFixed(2)} MiB`
}

function ModuleInstallDialog({ module, testFeed, busy, submitting, error, onClose, onInstall }: {
  module: NginxModule
  testFeed: boolean
  busy: boolean
  submitting: boolean
  error: Error | null
  onClose: () => void
  onInstall: (tag: string, confirmation: string) => void
}) {
  const switching = module.action === 'switch'
  const currentTag = switching ? module.current_tag : undefined
  const actionLabel = switching ? '切换版本' : '安装'
  const [selectedTag, setSelectedTag] = useState<string | null>(null)
  const releases = useInfiniteQuery({
    queryKey: ['nginx', 'module-releases', module.id], queryFn: ({ pageParam }) => getNginxModuleReleases(module.id, pageParam),
    initialPageParam: 1, staleTime: 0, getNextPageParam: (page) => page.next_page, retry: false, refetchOnWindowFocus: false,
  })
  const latest = releases.data?.pages[0]?.latest
  const tag = selectedTag ?? (latest !== currentTag ? latest : undefined)
  const tags = [...new Set(releases.data?.pages.flatMap((page) => page.tags) ?? [])]
  const preflight = useQuery({
    queryKey: ['nginx', 'module-preflight', module.id, currentTag, tag], queryFn: () => getNginxModulePreflight(module.id, tag!),
    enabled: !!tag && tag !== currentTag && tags.includes(tag) && !releases.isPending, staleTime: 0, retry: false, refetchOnWindowFocus: false,
    refetchInterval: (query) => {
      const state = query.state.data?.build?.state
      if (state === 'queued' || state === 'building') return 5_000
      if (state === 'pending_approval') return 10_000
      return false
    },
  })
  const build = useMutation({ mutationFn: (version: string) => requestNginxModuleBuild(module.id, version), onSuccess: () => { void preflight.refetch() } })
  const data = preflight.isError ? undefined : preflight.data
  const buildStatus = data?.build
  const buildLabels = { missing: '需构建', pending_approval: '等待管理员审核', queued: '构建排队中', building: '构建中', ready: '已构建', failed: '构建失败', unsupported: '需适配后构建' }
  const changed = !!(data?.confirmation || data?.build) && (data?.current_tag !== currentTag || !tag || !tags.includes(tag))
  const confirmation = changed ? undefined : data?.confirmation
  const runtimeDeps = data?.runtime_deps
  const assetSizeText = formatModuleBytes(data?.asset_size)

  return (
    <Modal opened title={`${module.name} · ${actionLabel}`} onClose={onClose} closeOnClickOutside={!submitting} closeOnEscape={!submitting} withCloseButton={!submitting}>
      <Stack gap="sm">
        {switching ? <Text size="sm">当前版本 <strong>{currentTag}</strong></Text> : null}
        {releases.isPending ? <Loader size="sm" /> : null}
        {releases.isError ? <><ErrorAlert error={releases.error} title="无法读取模块 Release" /><Button variant="default" onClick={() => void releases.refetch()}>重试</Button></> : null}
        {tags.length ? <Select label={switching ? '目标版本' : testFeed ? '测试版本' : '源码版本'} placeholder="请选择目标版本" value={tag ?? null}
          onChange={(value) => { build.reset(); setSelectedTag(value) }} disabled={submitting || build.isPending} searchable allowDeselect={false}
          data={tags.map((value) => ({
            value, disabled: value === currentTag,
            label: value + (value === currentTag ? '（当前版本）' : '') + (value === latest ? '（最新正式版）' : ''),
          }))} /> : null}
        {!releases.isPending && !releases.isError && !tags.length ? <Text size="sm">{testFeed ? '未找到测试版本。' : '未找到正式源码版本。'}</Text> : null}
        {releases.hasNextPage ? <Button variant="default" disabled={submitting} loading={releases.isFetchingNextPage}
          onClick={() => void releases.fetchNextPage()}>加载更早版本</Button> : null}

        {preflight.isFetching ? <Text size="sm" c="dimmed">正在验证签名及运行时兼容性…</Text> : null}

        {preflight.isError ? (
          <>
            <ErrorAlert error={preflight.error} title="模块预检失败" />
            <Button variant="default" disabled={preflight.isFetching} onClick={() => void preflight.refetch()}>重新检查</Button>
          </>
        ) : changed ? (
          <Alert color="yellow">模块状态或可用版本已变化，请刷新在线目录后重新选择。</Alert>
        ) : confirmation ? (
          <Alert color="orange" title={switching ? `确认切换 ${currentTag} → ${tag}` : `确认安装 ${data?.version || tag}${data?.version && data.version !== tag ? `（${tag}）` : ''}`}>
            <Stack gap={6}>
              <Text size="sm">
                <strong>目标环境：</strong>
                {data?.runtime || '当前 Nginx 实例'}
                {data?.os ? `（${data.os}${data.arch ? ` / ${data.arch}` : ''}）` : ''}
              </Text>
              {data?.symbol ? (
                <Text size="sm">
                  <strong>待加载模块：</strong>
                  <code>{data.symbol}.so</code>
                  {assetSizeText ? ` · ${assetSizeText}` : ''}
                  {data.asset_sha256 ? ` · SHA-256 ${data.asset_sha256.slice(0, 12)}…` : ''}
                </Text>
              ) : null}
              <Text size="sm">
                <strong>系统运行库依赖：</strong>
                {runtimeDeps ? (
                  runtimeDeps.installed ? (
                    <>声明依赖 <code>{runtimeDeps.shared_lib}</code>（当前系统已检测到，预计无需安装额外软件包）。</>
                  ) : runtimeDeps.packages?.length ? (
                    <>当前未检测到 <code>{runtimeDeps.shared_lib}</code>，安装时将通过 <code>{runtimeDeps.manager || '系统包管理器'}</code> 从系统官方源自动安装：<code>{runtimeDeps.packages.join(', ')}</code>。</>
                  ) : (
                    <>声明依赖 <code>{runtimeDeps.shared_lib}</code>，但当前系统未配置自动安装包；如试载缺少该库需手动从系统官方源安装。</>
                  )
                ) : (
                  '无额外系统运行库依赖。'
                )}
              </Text>
              {switching ? (
                <Text size="sm">将保留现有站点和模块配置。目标版本试载和配置检查通过后，面板将立即重启 Nginx 或 OpenResty，所有站点可能短暂中断。</Text>
              ) : (
                <Text size="xs" c="dimmed">安装前会再次校验签名并在隔离配置中执行 nginx -t 试载，通过后写入托管配置并平滑重载 Nginx。</Text>
              )}
            </Stack>
          </Alert>
        ) : buildStatus ? (
          <>
            <Alert color={buildStatus.state === 'failed' ? 'red' : buildStatus.state === 'pending_approval' ? 'yellow' : 'blue'} title={buildLabels[buildStatus.state]}>
              {buildStatus.message}
            </Alert>
            {buildStatus.can_submit && tag ? (
              <Button variant="light" loading={build.isPending} disabled={busy || releases.isError || preflight.isFetching} onClick={() => build.mutate(tag)}>申请构建</Button>
            ) : null}
            {build.isError ? <ErrorAlert error={build.error} title="构建请求未受理" /> : null}
            <Button variant="default" disabled={preflight.isFetching} onClick={() => void preflight.refetch()}>重新检查</Button>
          </>
        ) : data?.reason ? (
          <>
            <Alert color="yellow" title={switching ? '无法切换至此版本' : '此版本不可安装'}>{data.reason}</Alert>
            <Button variant="default" disabled={preflight.isFetching} onClick={() => void preflight.refetch()}>重新检查</Button>
          </>
        ) : null}

        {error ? <ErrorAlert error={error} title={`无法开始${actionLabel}`} /> : null}
        <Group justify="flex-end">
          <Button variant="default" onClick={onClose} disabled={submitting}>取消</Button>
          <Button color="red" loading={submitting} disabled={busy || releases.isFetching || releases.isError || preflight.isFetching || preflight.isError || !confirmation || !tag}
            onClick={() => { if (tag && confirmation) onInstall(tag, confirmation) }}>{switching ? '确认切换并重启' : '确认安装'}</Button>
        </Group>
      </Stack>
    </Modal>
  )
}
