import { Alert, Button, Group, Loader, Modal, Pagination, Progress, Stack, Text } from '@mantine/core'
import { useState } from 'react'
import type { useFileBatch } from '@/hooks/useFileBatch'

function BatchDetails({ items, failed }: { items: string[]; failed: number }) {
  const [page, setPage] = useState(1)
  const pageSize = 50
  const start = (page - 1) * pageSize
  return (
    <>
      <Stack key={page} gap={5} mah="35vh" style={{ overflowY: 'auto', overflowWrap: 'anywhere' }}>
        {items.slice(start, start + pageSize).map((text, index) => (
          <Text key={index} size="sm" c={start + index < failed ? 'red' : undefined}>{text}</Text>
        ))}
      </Stack>
      {items.length > pageSize && <Pagination size="xs" total={Math.ceil(items.length / pageSize)} value={page} onChange={setPage} />}
    </>
  )
}

export function FileBatchModal({ progress, decide, close, stop }: ReturnType<typeof useFileBatch>) {
  if (!progress) return null
  const { phase, kind, total, batchSize, completed, succeeded, conflicts, directories, failed, skipped, merging, stopping, details, message } = progress
  const action = { move: '移动', copy: '复制', extract: '解压' }[kind]
  const title = phase === 'confirm' ? `发现 ${conflicts} 个同名项目` : phase === 'done' ? `${action}结果` : merging ? '正在覆盖并合并' : `正在${action}`
  const percent = Math.floor(completed / total * 100)
  const copy = kind === 'copy'
  const done = phase === 'done'

  return (
    <Modal opened onClose={done ? close : () => undefined} withCloseButton={done} closeOnEscape={done} closeOnClickOutside={false} title={title} size="md">
      <Stack gap="md">
        {phase === 'running' && (copy ? (
          <Group><Loader size="sm" /><Text size="sm">正在复制 {total} 个项目…</Text></Group>
        ) : (
          <Stack gap="xs">
            <Progress value={percent} size="md" animated aria-label={`${action}进度`} />
            <Group justify="space-between">
              <Text size="sm">已处理 {completed} / {total} 项</Text>
              <Text size="sm" fw={600}>{percent}%</Text>
            </Group>
          </Stack>
        ))}
        {phase === 'confirm' && (
          <Alert color="yellow" title={`${conflicts - directories} 个文件，${directories} 个目录`}>
            覆盖将替换同名文件，并合并同名目录。目标目录中独有的内容会保留。跳过的项目将留在剪贴板中。
          </Alert>
        )}
        {message && <Alert color="yellow">{message}</Alert>}
        {!copy && (
          <Group gap="sm">
            <Text size="sm" c="teal">已{action} {succeeded} 项</Text>
            {conflicts > 0 && <Text size="sm" c="orange">同名冲突 {conflicts} 项</Text>}
            {skipped > 0 && <Text size="sm" c="dimmed">已跳过 {skipped} 项</Text>}
            {failed > 0 && <Text size="sm" c="red">未完成 {failed} 项</Text>}
          </Group>
        )}
        {details.length > 0 && <BatchDetails key={phase} items={details} failed={done ? failed : 0} />}
        {phase === 'confirm' && (
          <Group justify="flex-end">
            <Button variant="default" onClick={() => decide(false)}>全部跳过</Button>
            <Button color="red" onClick={() => decide(true)}>覆盖并合并</Button>
          </Group>
        )}
        {phase === 'running' && !copy && total - completed > batchSize && (
          <Group justify="flex-end"><Button variant="default" disabled={stopping} onClick={stop}>{stopping ? '正在停止…' : '本批完成后停止'}</Button></Group>
        )}
        {done && <Group justify="flex-end"><Button onClick={close}>关闭</Button></Group>}
      </Stack>
    </Modal>
  )
}
