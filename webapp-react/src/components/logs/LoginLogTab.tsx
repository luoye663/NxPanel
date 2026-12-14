import { Badge, Group, Text } from '@mantine/core'
import { useMemo } from 'react'
import type { MRT_ColumnDef } from 'mantine-react-table'
import { clearLoginAudit, getLoginAudit } from '@/api/logs'
import type { LoginAuditItem } from '@/api/types'
import { MonoText } from '@/components/common/MonoText'
import { StatusBadge } from '@/components/common/StatusBadge'
import { TimeCell } from '@/components/common/TimeCell'
import { AuditTable } from './AuditTable'

export function LoginLogTab() {
  const columns = useMemo<MRT_ColumnDef<LoginAuditItem>[]>(() => [
    { accessorKey: 'ip', header: '登录 IP', size: 150, Cell: ({ cell }) => <MonoText value={String(cell.getValue() || '')} maxWidth={150} /> },
    { accessorKey: 'user_agent', header: '浏览器 UA', size: 300, Cell: ({ cell }) => <MonoText value={String(cell.getValue() || '')} maxWidth={360} /> },
    { accessorKey: 'success', header: '状态', size: 100, Cell: ({ row }) => <StatusBadge kind="login" value={row.original.success} /> },
    { accessorKey: 'failure_reason', header: '失败原因', size: 180, Cell: ({ cell }) => <MonoText value={String(cell.getValue() || '')} maxWidth={180} /> },
    {
      id: 'methods',
      header: '验证方式',
      size: 150,
      Cell: ({ row }) => (
        <Group gap={4}>
          {row.original.totp_used ? <Badge color="yellow" variant="light">2FA</Badge> : null}
          {row.original.captcha_verified ? <Badge color="blue" variant="light">验证码</Badge> : null}
          {!row.original.totp_used && !row.original.captcha_verified ? <Text size="sm" c="dimmed">-</Text> : null}
        </Group>
      ),
    },
    { accessorKey: 'created_at', header: '时间', size: 180, Cell: ({ row }) => <TimeCell value={row.original.created_at} /> },
  ], [])

  return (
    <AuditTable
      label="登录日志"
      description="记录所有管理员登录尝试，包括成功和失败。"
      queryKey="login-audit"
      load={getLoginAudit}
      clear={clearLoginAudit}
      columns={columns}
    />
  )
}
