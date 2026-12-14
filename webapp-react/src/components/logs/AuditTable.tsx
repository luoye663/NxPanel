import { Button, Group, Text } from '@mantine/core'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { IconRefresh, IconTrash } from '@tabler/icons-react'
import { useState } from 'react'
import type { MRT_ColumnDef, MRT_PaginationState, MRT_RowData, MRT_TableOptions } from 'mantine-react-table'
import type { PaginatedData } from '@/api/types'
import { ErrorAlert } from '@/components/common/ErrorAlert'
import { DataTable } from '@/components/tables/DataTable'
import { confirmDanger } from '@/utils/confirm'
import { notifySuccess } from '@/utils/notify'

interface AuditTableProps<T extends MRT_RowData> {
  label: string
  description: string
  queryKey: string
  load: (params: { page: number; page_size: number }) => Promise<PaginatedData<T>>
  clear: () => Promise<{ ok: boolean }>
  columns: MRT_ColumnDef<T>[]
  renderRowActions?: MRT_TableOptions<T>['renderRowActions']
}

export function AuditTable<T extends MRT_RowData>({ label, description, queryKey, load, clear, columns, renderRowActions }: AuditTableProps<T>) {
  const queryClient = useQueryClient()
  const [pagination, setPagination] = useState<MRT_PaginationState>({ pageIndex: 0, pageSize: 20 })
  const [manualRefreshing, setManualRefreshing] = useState(false)
  const params = { page: pagination.pageIndex + 1, page_size: pagination.pageSize }
  const query = useQuery({
    queryKey: [queryKey, params],
    queryFn: () => load(params),
  })

  const clearMutation = useMutation({
    mutationFn: clear,
    onSuccess: async () => {
      notifySuccess({ message: `${label}已清空` })
      setPagination((current) => ({ ...current, pageIndex: 0 }))
      await queryClient.invalidateQueries({ queryKey: [queryKey] })
    },
  })

  function handleClear() {
    confirmDanger({
      title: `清空${label}`,
      message: `确定要清空所有${label}吗？此操作不可恢复。`,
      confirmLabel: '清空日志',
      errorTitle: `清空${label}失败`,
      onConfirm: async () => { await clearMutation.mutateAsync() },
    })
  }

  async function handleRefresh() {
    setManualRefreshing(true)
    try {
      // 手动刷新通常很快结束，保留一个最短时长让表格进度条有明确反馈。
      await Promise.all([query.refetch(), new Promise((resolve) => window.setTimeout(resolve, 300))])
    } finally {
      setManualRefreshing(false)
    }
  }

  return (
    <>
      {query.isError ? <ErrorAlert error={query.error} title={`加载${label}失败`} /> : null}
      <DataTable
        columns={columns}
        renderRowActions={renderRowActions}
        data={query.data?.items ?? []}
        rowCount={query.data?.total ?? 0}
        loading={query.isLoading || query.isFetching || manualRefreshing}
        pagination={pagination}
        onPaginationChange={setPagination}
        emptyText={`暂无${label}`}
        toolbarActions={(
          <Group justify="space-between" w="100%" gap="sm">
            <Text size="sm" c="dimmed">{description}</Text>
            <Group gap="xs">
              <Button variant="light" leftSection={<IconRefresh size={16} />} loading={query.isFetching || manualRefreshing} onClick={handleRefresh}>刷新</Button>
              <Button color="red" variant="light" leftSection={<IconTrash size={16} />} loading={clearMutation.isPending} onClick={handleClear}>清空日志</Button>
            </Group>
          </Group>
        )}
      />
    </>
  )
}
