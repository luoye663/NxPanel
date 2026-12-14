import { useEffect, useRef, useState } from 'react'
import { ActionIcon, Alert, Badge, Button, Group, Modal, Paper, SegmentedControl, SimpleGrid, Stack, Text } from '@mantine/core'
import { IconRefresh } from '@tabler/icons-react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { queryKeys, useUpgradeCheckMutation } from '@/api/hooks'
import { ApiError } from '@/api/client'
import { activateUpgrade, cancelUpgrade, prepareUpgrade, setUpgradeChannel } from '@/api/system'
import type { UpgradeStatus } from '@/api/types'
import { notifyError } from '@/utils/notify'
import { UpgradeNotes, UpgradeTrust } from './UpgradeDetails'
import { useUpgradeMonitor } from './useUpgradeMonitor'
import { isApplyingUpdate, type ProgressView, UpgradeProgress, upgradeView } from './UpgradeProgress'

const reconnectKey = 'nxpanel-upgrade-reconnect'
const reconnectLimit = 15 * 60 * 1000

type Reconnect = { id: string; startedAt: number; reopen?: boolean }
type DownloadAttempt = { id?: string; version: string; previousStartedAt?: string }

function loadReconnect(): Reconnect | null {
  try {
    const stored = JSON.parse(sessionStorage.getItem(reconnectKey) || 'null') as Reconnect | null
    return stored && Date.now() - stored.startedAt < reconnectLimit ? stored : null
  } catch {
    return null
  }
}

function saveReconnect(pending: Reconnect | null) {
  try {
    if (pending) sessionStorage.setItem(reconnectKey, JSON.stringify(pending))
    else sessionStorage.removeItem(reconnectKey)
  } catch {
    return
  }
}

function showError(error: Error) {
  notifyError({ message: error.message })
}

function activationFailure(task: NonNullable<UpgradeStatus['task']>) {
  switch (task.phase) {
    case 'rolled_back': return task.error || '更新失败，已恢复原版本。'
    case 'blocked': return task.error || '自动恢复失败，请查看更新服务日志。'
    case 'failed': return task.error || '应用更新失败，请查看更新服务日志。'
    default: return null
  }
}

export function VersionUpdate() {
  const [opened, setOpened] = useState(false)
  const [confirmingRestart, setConfirmingRestart] = useState(false)
  const [reconnect, setReconnect] = useState(loadReconnect)
  const [unconfirmedTask, setUnconfirmedTask] = useState<string | null>(null)
  const [completedTask, setCompletedTask] = useState<string | null>(null)
  const [failure, setFailure] = useState<ProgressView | null>(null)
  const downloadAttempt = useRef<DownloadAttempt | null>(null)
  const localActivation = useRef<string | null>(null)
  const cache = useQueryClient()
  const query = useUpgradeMonitor(opened, Boolean(reconnect))
  const status = query.data
  const task = status?.task
  const download = status?.download
  const updateCache = (data: UpgradeStatus) => cache.setQueryData(queryKeys.upgradeStatus, data)

  function reportFailure(view: ProgressView, message: string) {
    if (opened) setFailure({ ...view, failure: message })
    notifyError({ message })
  }

  const check = useUpgradeCheckMutation()
  const channel = useMutation({ mutationFn: setUpgradeChannel, onSuccess: updateCache, onError: showError })
  const prepare = useMutation({
    mutationFn: prepareUpgrade,
    onMutate: () => {
      setFailure(null)
      downloadAttempt.current = null
      return cache.getQueryData<UpgradeStatus>(queryKeys.upgradeStatus)?.progress?.events[0]?.at
    },
    onSuccess: async (data, version, previousStartedAt) => {
      await cache.cancelQueries({ queryKey: queryKeys.upgradeStatus, exact: true })
      if (data.download?.version === version) {
        downloadAttempt.current = { id: data.download.attempt_id, version, previousStartedAt }
      }
      updateCache(data)
    },
    onError: showError,
  })
  const cancel = useMutation({ mutationFn: cancelUpgrade, onSuccess: updateCache, onError: showError })
  const activate = useMutation({
    mutationFn: activateUpgrade,
    onError: (error) => {
      if (error instanceof ApiError && error.status === 409) {
        localActivation.current = null
        setReconnect(null)
        saveReconnect(null)
        showError(error)
      }
    },
  })

  useEffect(() => {
    const attempt = downloadAttempt.current
    if (!attempt || !status) return
    const download = status.download
    if (download && (download.version !== attempt.version || download.attempt_id !== attempt.id)) {
      downloadAttempt.current = null
      return
    }
    if (download && !download.error) return
    downloadAttempt.current = null
    const progress = status.progress
    const history = progress && progress.version === attempt.version && !progress.task_id
      && progress.events[0]?.at !== attempt.previousStartedAt ? progress : undefined
    if (download?.error || history?.stage === 'interrupted' || history?.stage === 'download_failed') {
      const interrupted = history?.stage === 'interrupted' || download?.stage === 'interrupted'
      const message = download?.error || (interrupted ? '下载或校验已中断，请重试。' : '下载或校验失败，请重试。')
      reportFailure({ version: attempt.version, stage: interrupted ? 'interrupted' : 'download_failed', history }, message)
    }
  }, [status])

  useEffect(() => {
    if (!opened) {
      setFailure(null)
      setCompletedTask(null)
      setConfirmingRestart(false)
    }
  }, [opened])

  useEffect(() => {
    if (task?.phase !== 'prepared') {
      setConfirmingRestart(false)
    }
  }, [task?.phase])

  useEffect(() => {
    if (!reconnect) return
    const finish = () => {
      localActivation.current = null
      saveReconnect(null)
      setReconnect(null)
    }
    if (task?.id === reconnect.id && task.phase === 'committed' && status?.current_version === task.version) {
      if (reconnect.reopen) {
        setCompletedTask(task.id)
        setOpened(true)
        finish()
        return
      }
      saveReconnect({ ...reconnect, reopen: true, startedAt: Date.now() })
      window.location.reload()
      return
    }
    if (task?.id === reconnect.id) {
      const failure = activationFailure(task)
      if (failure) {
        const notify = localActivation.current === task.id
        finish()
        if (notify) {
          const history = status?.progress?.task_id === task.id ? status.progress : undefined
          reportFailure({ version: task.version, stage: task.phase === 'rolled_back' ? 'rolled_back' : 'failed', history }, failure)
        }
        return
      }
    }
    const timeout = window.setTimeout(() => {
      finish()
      setUnconfirmedTask(reconnect.id)
      notifyError({ message: '未能确认更新结果。请重新检查面板状态；如无法访问，请查看更新服务日志。' })
    }, Math.max(0, reconnectLimit - (Date.now() - reconnect.startedAt)))
    return () => window.clearTimeout(timeout)
  }, [reconnect, status?.current_version, task])

  function confirmRestart(taskID: string) {
    const pending = { id: taskID, startedAt: Date.now() }
    localActivation.current = pending.id
    saveReconnect(pending)
    setReconnect(pending)
    setUnconfirmedTask(null)
    setConfirmingRestart(false)
    activate.mutate(taskID)
  }

  if (!status) return null

  const prepared = task?.phase === 'prepared'
  const applying = isApplyingUpdate(task?.phase)
  const blocked = task?.phase === 'blocked'
  const downloading = Boolean(download && !download.error)
  const busy = check.isPending || channel.isPending || prepare.isPending || cancel.isPending || Boolean(reconnect) || applying || downloading
  const unconfirmed = Boolean(unconfirmedTask && task?.id === unconfirmedTask && (applying || prepared))
  const activating = Boolean(reconnect && !reconnect.reopen && !(task?.id === reconnect.id && activationFailure(task)))
  const checked = Boolean(status.checked_at && new Date(status.checked_at).getUTCFullYear() > 1)
  const showCompleted = Boolean(completedTask && task?.id === completedTask && task.phase === 'committed' && status.current_version === task.version)
  const view = upgradeView(status, {
    preparing: prepare.isPending ? prepare.variables : undefined,
    activating, offline: query.isError, unconfirmed, completed: showCompleted, failure,
  })
  const { stage, badge, version } = view || {}
  const installBlocked = !view && !status.installable && !status.error && (status.has_upgrade || Boolean(status.install_block_reason))
  const installBlockReason = status.install_block_reason || (
    status.managed ? '此版本没有可验证的兼容更新包。' : '当前部署未启用本机更新服务。'
  )
  const channelVersion = status.latest_version || (
    status.error ? '检查失败' : !checked ? '尚未检查' : status.channel === 'preview' ? '暂无预览版' : '暂无稳定版'
  )

  return (
    <>
      <Badge component="button" type="button" className="versionBadge" aria-haspopup="dialog" onClick={() => {
        if (!busy && !prepared && !checked) {
          check.mutate()
        }
        setOpened(true)
      }}
        color={badge || status.has_upgrade ? 'orange' : 'gray'} variant={badge || status.has_upgrade ? 'light' : 'outline'}>
        {badge || `程序版本: ${status.current_version || '版本未知'}`}
      </Badge>
      <Modal opened={opened} onClose={() => setOpened(false)} title="程序更新" size="lg" centered
        closeButtonProps={{ 'aria-label': '关闭程序更新' }}>
        <Stack gap="sm">
          {view ? (
            <UpgradeProgress status={status} {...view} />
          ) : (
            <>
              <Group justify="space-between">
                <SegmentedControl value={status.channel || 'stable'} disabled={busy}
                  data={[{ label: '稳定版', value: 'stable' }, { label: '预览版', value: 'preview' }]}
                  onChange={(value) => channel.mutate(value === 'preview' ? 'preview' : 'stable')} />
                <ActionIcon variant="subtle" aria-label="检查更新" disabled={busy} loading={check.isPending}
                  onClick={() => check.mutate(undefined, { onError: showError })}>
                  <IconRefresh size={16} />
                </ActionIcon>
              </Group>
              <SimpleGrid cols={2} spacing="xs">
                <Paper withBorder bg="var(--mantine-color-default-hover)" px="sm" py="xs">
                  <Text size="xs" c="dimmed">当前版本</Text>
                  <Text fw={700} size="md" style={{ overflowWrap: 'anywhere' }}>{status.current_version || '版本未知'}</Text>
                </Paper>
                <Paper withBorder bg="var(--mantine-color-default-hover)" px="sm" py="xs">
                  <Text size="xs" c="dimmed">通道版本</Text>
                  <Text fw={700} size="md" c={status.has_upgrade ? 'blue' : undefined} style={{ overflowWrap: 'anywhere' }}>{channelVersion}</Text>
                </Paper>
              </SimpleGrid>
              {(status.has_upgrade || installBlocked) && <UpgradeTrust status={status} checked={checked} />}
            </>
          )}
          {(!stage || version === status.latest_version) && <UpgradeNotes status={status} collapsed={Boolean(stage)} />}
          {!stage && status.error && <Alert color="red">{status.error}</Alert>}
          {status.docker && <Text size="xs" c="dimmed">仅更新容器内的面板程序；删除并重建容器后，使用所选镜像的版本。</Text>}
          {stage === 'prepared' && task ? (
            confirmingRestart ? (
              <Alert color="orange" variant="light" title={`确认重启并应用 ${task.version}？`}>
                <Stack gap="xs">
                  <Text size="xs">面板和 Agent 会短暂断开，站点 Nginx 不重启。请不要重复确认。</Text>
                  <Group justify="flex-end" gap="xs">
                    <Button size="xs" variant="default" disabled={busy} onClick={() => setConfirmingRestart(false)}>取消</Button>
                    <Button size="xs" color="orange" disabled={busy} onClick={() => confirmRestart(task.id)}>确认重启并应用</Button>
                  </Group>
                </Stack>
              </Alert>
            ) : (
              <Group grow>
                <Button disabled={busy} onClick={() => setConfirmingRestart(true)}>重启并应用</Button>
                <Button variant="default" disabled={busy} onClick={() => cancel.mutate(task.id)}>放弃</Button>
              </Group>
            )
          ) : view?.failure && !blocked ? (
            <Group grow>
              <Button variant="default" onClick={() => setFailure(null)}>返回版本信息</Button>
              {status.installable && version === status.latest_version && (
                <Button disabled={busy} onClick={() => prepare.mutate(status.latest_version)}>重试</Button>
              )}
            </Group>
          ) : stage === 'unconfirmed' ? (
            <Button variant="default" loading={query.isFetching} onClick={async () => {
              const result = await query.refetch()
              if (result.isSuccess && result.data.task?.phase === 'prepared') setUnconfirmedTask(null)
            }}>重新检查面板状态</Button>
          ) : downloading || prepare.isPending ? (
            <Text size="xs" ta="center" c="dimmed">可关闭此窗口，下载和校验将在后台继续。</Text>
          ) : stage ? null : status.installable ? (
            <Button disabled={busy} onClick={() => prepare.mutate(status.latest_version)}>立即更新</Button>
          ) : installBlocked ? (
            <Stack gap="xs">
              <Button disabled>立即更新</Button>
              <Alert color="yellow" variant="light" py="xs">
                <Text size="xs">{installBlockReason}</Text>
              </Alert>
            </Stack>
          ) : !status.error && status.no_upgrade_reason && (
            <Text size="xs" c="dimmed">{status.no_upgrade_reason}</Text>
          )}
        </Stack>
      </Modal>
    </>
  )
}
