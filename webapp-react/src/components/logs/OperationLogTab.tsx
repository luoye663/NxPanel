import { ActionIcon, Tooltip } from '@mantine/core'
import { IconEye } from '@tabler/icons-react'
import { useMemo, useState } from 'react'
import type { MRT_ColumnDef } from 'mantine-react-table'
import { clearOperations, getOperations } from '@/api/operations'
import type { OperationItem } from '@/api/types'
import { MonoText } from '@/components/common/MonoText'
import { StatusBadge } from '@/components/common/StatusBadge'
import { TimeCell } from '@/components/common/TimeCell'
import { OperationResultDrawer } from './OperationResultDrawer'
import { AuditTable } from './AuditTable'

export function OperationLogTab() {
  const [selectedOperationId, setSelectedOperationId] = useState<string | null>(null)
  const columns = useMemo<MRT_ColumnDef<OperationItem>[]>(() => [
    { accessorKey: 'action', header: '操作', size: 170 },
    { accessorKey: 'target_type', header: '目标类型', size: 110, Cell: ({ cell }) => <StatusBadge kind="task" value="other" label={String(cell.getValue() || '-')} /> },
    { accessorKey: 'target_id', header: '目标 ID', size: 170, Cell: ({ cell }) => <MonoText value={String(cell.getValue() || '')} maxWidth={160} /> },
    { accessorKey: 'status', header: '状态', size: 110, Cell: ({ cell }) => <StatusBadge kind="operation" value={String(cell.getValue() || '')} /> },
    { accessorKey: 'message', header: '消息', size: 260, Cell: ({ cell }) => <MonoText value={String(cell.getValue() || '')} maxWidth={320} /> },
    { accessorKey: 'created_at', header: '时间', size: 180, Cell: ({ row }) => <TimeCell value={row.original.created_at} /> },
  ], [])

  return (
    <>
      <AuditTable
        label="操作日志"
        description="全局写操作、状态变更与失败回滚记录。"
        queryKey="operations"
        load={getOperations}
        clear={clearOperations}
        columns={columns}
        renderRowActions={({ row }) => (
          <Tooltip label="查看详情">
            <ActionIcon variant="subtle" aria-label="查看操作详情" onClick={() => setSelectedOperationId(row.original.id)}>
              <IconEye size={16} />
            </ActionIcon>
          </Tooltip>
        )}
      />
      <OperationResultDrawer
        opened={Boolean(selectedOperationId)}
        operationId={selectedOperationId}
        onClose={() => setSelectedOperationId(null)}
      />
    </>
  )
}
