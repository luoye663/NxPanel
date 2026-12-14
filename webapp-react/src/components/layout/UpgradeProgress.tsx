import { Accordion, Box, Group, Loader, Progress, Stack, Text, ThemeIcon } from '@mantine/core'
import { IconArrowRight, IconCheck, IconClock, IconHistory, IconX } from '@tabler/icons-react'
import type { UpgradeDownload, UpgradeProgressStage, UpgradeStatus } from '@/api/types'

type Stage = UpgradeProgressStage | 'preparing' | 'waiting' | 'unconfirmed'

const labels: Record<Stage, string> = {
  preparing: '正在准备更新',
  downloading: '正在下载更新包',
  validating: '正在校验并暂存',
  download_failed: '下载或校验失败',
  interrupted: '下载或校验已中断',
  prepared: '更新包已验证，等待手动重启',
  applying: '正在重启并应用更新',
  waiting: '正在等待面板重新连接…',
  unconfirmed: '更新结果尚未确认，请重新检查面板状态。',
  trial: '正在验证新版本',
  restoring: '正在恢复原版本',
  verifying_previous: '正在验证恢复的版本',
  committed: '更新完成',
  rolled_back: '更新失败，已恢复原版本',
  blocked: '自动恢复失败',
  failed: '更新失败',
  cancelled: '已放弃本次更新',
}

const timeFormat = new Intl.DateTimeFormat('zh-CN', { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false })
const steps = ['准备更新', '下载更新包', '校验并暂存', '重启并应用', '验证新版本']
const stepIndex: Partial<Record<Stage, number>> = {
  preparing: 0, downloading: 1, validating: 2, prepared: 3, applying: 3, waiting: 3, trial: 4,
}

export function isApplyingUpdate(phase?: string): phase is 'applying' | 'trial' | 'restoring' | 'verifying_previous' {
  return phase === 'applying' || phase === 'trial' || phase === 'restoring' || phase === 'verifying_previous'
}

function downloadPercent(download?: UpgradeDownload) {
  return download && download.total > 0 ? Math.min(100, Math.floor(100 * download.received / download.total)) : null
}

function size(bytes: number) {
  return bytes < 1024 ? `${bytes} B` : bytes < 1024 ** 2 ? `${(bytes / 1024).toFixed(1)} KB` : `${(bytes / 1024 ** 2).toFixed(1)} MB`
}

export type ProgressView = {
  badge?: string
  stage: Stage
  version: string
  history?: UpgradeStatus['progress']
  failure?: string
}

type ViewState = {
  preparing?: string
  activating: boolean
  offline: boolean
  unconfirmed: boolean
  completed: boolean
  failure: ProgressView | null
}

export function upgradeView(status: UpgradeStatus, state: ViewState): ProgressView | null {
  const { task, download, progress } = status
  if (state.preparing) return { version: state.preparing, stage: 'preparing', badge: '准备中' }

  // 暂存后以更新器的任务 ID 为准，不能把上一次同版本更新的日志带入当前任务。
  const history = task && progress?.task_id === task.id ? progress : undefined
  const version = task?.version || status.latest_version || ''
  if (task?.phase === 'blocked') {
    return { version, stage: 'blocked', failure: task.error || '自动恢复失败，请查看更新服务日志。', history }
  }
  if (state.unconfirmed) return { version, stage: 'unconfirmed', badge: '待确认', history }
  if (state.activating || isApplyingUpdate(task?.phase)) {
    if (state.offline) return { version, stage: 'waiting', badge: '重连中', history }
    const stage = task && isApplyingUpdate(task.phase) ? task.phase : 'applying'
    return { version, stage, badge: '更新中', history }
  }
  if (task?.phase === 'prepared') return { version, stage: 'prepared', badge: '待重启', history }
  if (download && !download.error) {
    const validating = progress?.version === download.version && progress?.stage === 'validating'
    const stage = download.stage || (validating ? 'validating' : 'downloading')
    const percent = downloadPercent(download)
    const badge = stage === 'preparing' ? '准备中' : stage === 'validating' ? '校验中'
      : percent === null ? '下载中' : `下载 ${percent}%`
    const log = !progress?.task_id && progress?.version === download.version && progress.stage === stage ? progress : undefined
    return { version: download.version, stage, badge, history: log }
  }
  if (state.completed) return { version, stage: 'committed', history }
  return state.failure
}

export function UpgradeProgress({ status, stage, version, history, failure }: ProgressView & { status: UpgradeStatus }) {
  const { download, current_version } = status
  const percent = stage === 'downloading' ? downloadPercent(download) : null
  const active = stepIndex[stage]
  const completed = stage === 'committed'
  const paused = stage === 'prepared' || stage === 'unconfirmed'
  const color = failure ? 'red' : completed ? 'green' : paused ? 'orange' : 'blue'

  return (
    <Stack gap="sm" component="section" aria-label="更新进度">
      <Group justify="center" gap="xs" style={{ overflowWrap: 'anywhere' }}>
        {current_version && current_version !== version && (
          <>
            <Text size="sm" c="dimmed">{current_version}</Text>
            <IconArrowRight size={16} color="var(--mantine-color-dimmed)" />
          </>
        )}
        <Text fw={700} size="lg">{version}</Text>
      </Group>
      <Box bg={`var(--mantine-color-${color}-light)`} p="md" style={{ borderRadius: 'var(--mantine-radius-md)' }}>
        <Group gap="xs" wrap="nowrap">
          {failure || completed || paused ? (
            <ThemeIcon color={color} radius="xl" size="sm">
              {failure ? <IconX size={14} /> : completed ? <IconCheck size={14} /> : <IconClock size={14} />}
            </ThemeIcon>
          ) : <Loader size="xs" />}
          <Text size="sm" fw={600} role="status" flex={1}>{labels[stage]}</Text>
          {percent !== null && <Text fw={700} c="blue" style={{ fontVariantNumeric: 'tabular-nums' }}>{percent}%</Text>}
        </Group>
        {percent !== null && download && (
          <>
            <Progress mt="sm" aria-label="下载进度" value={percent} size="md" radius="xl" />
            <Text mt={6} size="xs" c="dimmed">{size(download.received)} / {size(download.total)}</Text>
          </>
        )}
        {failure && <Text mt={6} size="sm" role="alert">{failure}</Text>}
      </Box>
      {active !== undefined && (
        <Stack component="ol" gap={8} m={0} px={4} style={{ listStyle: 'none' }}>
          {steps.map((label, index) => (
            <Group component="li" key={label} gap="xs" aria-current={index === active ? 'step' : undefined}>
              <ThemeIcon size={21} radius="xl" variant={index === active ? 'filled' : 'light'}
                color={index < active ? 'green' : index === active ? color : 'gray'}>
                {index < active ? <IconCheck size={14} /> : <Text size="xs" fw={600}>{index + 1}</Text>}
              </ThemeIcon>
              <Text size="sm" c={index > active ? 'dimmed' : undefined} fw={index === active ? 600 : 400}>{label}</Text>
            </Group>
          ))}
        </Stack>
      )}
      {history && (
        <Accordion styles={{ label: { paddingBlock: 8 } }}>
          <Accordion.Item value="history">
            <Accordion.Control px={4} icon={<IconHistory size={16} />}>
              <Text size="sm" fw={500}>更新日志</Text>
            </Accordion.Control>
            <Accordion.Panel>
              <Stack gap={6} mah="min(10rem, 25dvh)" style={{ overflowY: 'auto' }} tabIndex={0}>
                {history.events.slice().reverse().map((event) => (
                  <Group key={event.stage} gap="xs" wrap="nowrap" align="flex-start">
                    <Text component="time" dateTime={event.at} size="xs" c="dimmed" ff="monospace">{timeFormat.format(new Date(event.at))}</Text>
                    <Text size="xs">{labels[event.stage] || '更新状态未知'}</Text>
                  </Group>
                ))}
              </Stack>
            </Accordion.Panel>
          </Accordion.Item>
        </Accordion>
      )}
    </Stack>
  )
}
