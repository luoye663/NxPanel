import { useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'
import type { FileApiBridge } from '@/hooks/useFileApi'
import type { useFileClipboard } from '@/hooks/useFileClipboard'
import { notifySuccess } from '@/utils/notify'

type BatchKind = 'move' | 'copy' | 'extract'

// 与 Agent 批次上限保持一致，操作之间串行等待服务端确认。
const batchSizes = { move: 64, extract: 8 } as const

export interface FileBatchProgress {
  kind: BatchKind
  phase: 'running' | 'confirm' | 'done'
  total: number
  batchSize: number
  completed: number
  succeeded: number
  conflicts: number
  directories: number
  skipped: number
  failed: number
  merging: boolean
  stopping: boolean
  details: string[]
  message?: string
}

interface BatchOptions {
  kind: BatchKind
  paths: string[]
  sourceDir: string
  destDir: string
  directories?: Set<string>
}

export function useFileBatch(fileApi: FileApiBridge, siteId: string | undefined, clipboard: ReturnType<typeof useFileClipboard>, clearSelection: () => void) {
  const queryClient = useQueryClient()
  const [progress, setProgress] = useState<FileBatchProgress | null>(null)
  const active = useRef<AbortController | null>(null)
  const decision = useRef<((overwrite: boolean) => void) | null>(null)
  const stopping = useRef(false)

  useEffect(() => {
    setProgress(null)
    return () => {
      active.current?.abort()
      active.current = null
      decision.current?.(false)
      decision.current = null
    }
  }, [siteId])

  async function start({ kind, paths, sourceDir, destDir, directories }: BatchOptions) {
    if (active.current || !paths.length) return
    const controller = new AbortController()
    active.current = controller
    stopping.current = false
    const { signal } = controller
    const remaining = new Set(kind === 'move' ? paths : [])
    const batchSize = kind === 'copy' ? paths.length : batchSizes[kind]
    const conflicts: string[] = []
    const issues: string[] = []
    const outputs: string[] = []
    const counts: FileBatchProgress = {
      kind, phase: 'running', total: paths.length, batchSize, completed: 0, succeeded: 0, conflicts: 0,
      directories: 0, skipped: 0, failed: 0, merging: false, stopping: false, details: [],
    }
    const report = () => {
      if (!signal.aborted) setProgress({ ...counts, stopping: stopping.current })
    }

    async function processBatches(items: string[], overwrite: boolean) {
      for (let offset = 0; offset < items.length && !stopping.current && !signal.aborted; offset += batchSize) {
        const batch = items.slice(offset, offset + batchSize)
        const { results } = kind === 'move'
          ? await fileApi.moveBatch(batch, destDir, overwrite, signal)
          : await fileApi.extractBatch(batch, destDir, signal)
        if (results.length !== batch.length || results.some((item, index) => item.path !== batch[index])) {
          throw new Error('批量操作返回的项目与请求不一致')
        }
        for (const item of results) {
          const name = item.path.split('/').pop() || item.path
          counts.completed++
          if (overwrite) counts.conflicts--
          if (item.status === 'success') {
            remaining.delete(item.path)
            counts.succeeded++
            if (kind === 'extract') outputs.push(`${name} → ${item.destination}`)
          } else if (item.status === 'conflict' && !overwrite && kind === 'move') {
            conflicts.push(item.path)
            counts.conflicts++
            if (directories?.has(item.path)) counts.directories++
          } else {
            counts.failed++
            issues.push(`${name} · ${item.status === 'partial' ? '部分移动，' : ''}${item.error || '操作失败'}`)
          }
        }
        report()
      }
    }

    report()
    try {
      if (kind === 'copy') {
        await fileApi.copy(paths, destDir)
        counts.succeeded = paths.length
        counts.completed = paths.length
        if (!signal.aborted) clipboard.clearClipboard()
      } else {
        await processBatches(paths, false)
        // 收齐所有批次的冲突后只询问一次。第二轮只发送冲突项，单独显示合并进度。
        if (conflicts.length && !signal.aborted && !stopping.current) {
          counts.phase = 'confirm'
          counts.details = conflicts.map((path) => path.split('/').pop() || path)
          report()
          const overwrite = await new Promise<boolean>((resolve) => { decision.current = resolve })
          decision.current = null
          if (overwrite && !signal.aborted) {
            counts.phase = 'running'
            counts.merging = true
            counts.total = conflicts.length
            counts.completed = 0
            counts.details = []
            report()
            await processBatches(conflicts, true)
          } else {
            counts.skipped = conflicts.length
            counts.conflicts = 0
          }
        }
      }
    } catch (error) {
      counts.message = `${error instanceof Error ? error.message : '请求失败'}。本批结果未确认，请核实文件状态后再操作。`
    } finally {
      if (!signal.aborted) {
        if (kind === 'move') clipboard.retain([...remaining])
        clearSelection()
        if (stopping.current && !counts.message && counts.succeeded < paths.length) counts.message = '已停止，剩余项目未继续处理。'
        if (counts.message || counts.failed || counts.skipped || kind === 'extract') {
          counts.phase = 'done'
          counts.details = [...issues, ...outputs]
          report()
        } else {
          setProgress(null)
          notifySuccess({ message: kind === 'copy' ? '复制完成' : `已移动 ${counts.succeeded} 项` })
        }
        active.current = null
      }
      // 即使断连也可能已有部分写入。刷新活动目录，并使源目录的缓存立即失效。
      for (const path of new Set([sourceDir, destDir])) {
        void queryClient.invalidateQueries({ queryKey: ['files', siteId || 'global', path], exact: true })
      }
    }
  }

  function stop() {
    stopping.current = true
    setProgress((current) => current && { ...current, stopping: true })
  }

  return { start, progress, stop, decide: (overwrite: boolean) => decision.current?.(overwrite), close: () => setProgress(null) }
}
