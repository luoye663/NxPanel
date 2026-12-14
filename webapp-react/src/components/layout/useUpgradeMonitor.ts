import { useState } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import { queryKeys } from '@/api/hooks'
import { getUpgradeStatus, upgradeDownloadStreamURL } from '@/api/system'
import type { UpgradeDownload, UpgradeStatus } from '@/api/types'
import { useEventSource } from '@/hooks/useEventSource'

type Snapshot = UpgradeDownload & Pick<UpgradeStatus, 'progress'>

export function useUpgradeMonitor(opened: boolean, reconnecting: boolean) {
  const cache = useQueryClient()
  const [streaming, setStreaming] = useState<string | null>(null)
  const query = useQuery({
    queryKey: queryKeys.upgradeStatus,
    queryFn: getUpgradeStatus,
    retry: false,
    refetchInterval: ({ state }) => {
      const download = state.data?.download
      if (download && !download.error) {
        // 收到首帧后才暂停轮询，兼容旧版 API 和无法建立 SSE 的代理。
        return streaming && streaming === download.attempt_id ? false : 2000
      }
      return reconnecting || opened ? 2000 : 6 * 60 * 60 * 1000
    },
    refetchIntervalInBackground: reconnecting,
  })
  const download = query.data?.download
  const id = download && !download.error ? download.attempt_id : undefined

  // 订阅跟随右上角的下载任务，关闭弹窗后仍可查看进度。
  useEventSource(id && typeof EventSource !== 'undefined' ? upgradeDownloadStreamURL(id) : null, {
    onMessage(event) {
      let snapshot: Snapshot
      try {
        snapshot = JSON.parse(event.data)
      } catch {
        setStreaming(null)
        return
      }
      if (!id || snapshot?.attempt_id !== id || snapshot.version !== download?.version) return
      if (snapshot.stage === 'prepared' || snapshot.error) return
      if (streaming !== id) {
        // 断线恢复时丢弃尚未返回的轮询结果，避免旧字节数覆盖新快照。
        void cache.cancelQueries({ queryKey: queryKeys.upgradeStatus, exact: true })
        setStreaming(id)
      }
      const { progress, ...next } = snapshot
      cache.setQueryData<UpgradeStatus>(queryKeys.upgradeStatus, (current) => {
        const previous = current?.download
        if (!previous || previous.attempt_id !== id || previous.error || next.received < previous.received) return current
        if (previous.stage === 'validating' && next.stage !== 'validating') return current
        return { ...current, download: next, progress }
      })
    },
    onDone() {
      // 只有完整状态包含更新器分配的任务 ID 和可用操作。
      setStreaming(null)
      void query.refetch()
    },
    onError: () => setStreaming(null),
  })
  return query
}
