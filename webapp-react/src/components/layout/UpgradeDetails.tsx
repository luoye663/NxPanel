import { Accordion, Anchor, Badge, Box, Group, Paper, Stack, Text } from '@mantine/core'
import { IconFileText, IconShield, IconShieldCheck, IconShieldExclamation } from '@tabler/icons-react'
import type { UpgradeStatus } from '@/api/types'

function verification(status: UpgradeStatus, versionVerified: boolean) {
  const trust = status.trust
  if (!trust?.root_key_configured) return { color: 'red', label: '未内置根公钥' }
  if (!trust.root_key_valid) return { color: 'red', label: '根公钥格式无效' }
  if (versionVerified) {
    return { color: 'green', label: '版本验证已通过' }
  }
  // 更新器未启用、缺少适配包等安装限制不等于验签失败。
  if (['trust_verify_failed', 'trust_policy_expired', 'trust_sync_failed', 'manifest_signature_invalid', 'manifest_invalid'].includes(status.install_block_code || '')) {
    return { color: 'orange', label: '未通过验证' }
  }
  return trust.trust_verified ? { color: 'blue', label: '信任清单已校验' } : { color: 'gray', label: '待校验' }
}

export function UpgradeTrust({ status, checked }: { status: UpgradeStatus; checked: boolean }) {
  const { trust } = status
  if (!trust) return null
  const versionVerified = Boolean(trust.verified_version && trust.verified_version === status.latest_version)
  const { color, label } = verification(status, versionVerified)
  const Shield = color === 'gray' ? IconShield : color === 'red' || color === 'orange' ? IconShieldExclamation : IconShieldCheck
  return (
    <Accordion key={status.latest_version} styles={{ label: { paddingBlock: 8 } }}>
      <Accordion.Item value="trust">
        <Accordion.Control px={4}>
          <Group justify="space-between" gap="xs" mr="xs">
            <Group gap={6} c={`${color}.8`}>
              <Shield size={17} />
              <Text size="sm" fw={500}>{label}</Text>
            </Group>
            <Text size="xs" c="dimmed">校验详情</Text>
          </Group>
        </Accordion.Control>
        <Accordion.Panel>
          <Paper bg="var(--mantine-color-default-hover)" p="xs">
            <Stack gap="xs" mah="min(14rem, 30dvh)" style={{ overflowY: 'auto', overflowWrap: 'anywhere' }} tabIndex={0}>
              {versionVerified && (
                <Text size="xs" c="green.8">
                  {trust.verified_version}（{trust.verified_platform}）已通过 Root 公钥与更新公钥（{trust.verified_key_id}）签名校验。
                </Text>
              )}
              <Box>
                <Text size="xs" c="dimmed">Root 公钥</Text>
                {trust.root_key ? (
                  <Text size="xs" ff="monospace" style={{ overflowWrap: 'anywhere' }}>
                    {trust.root_key.id}:{trust.root_key.public_key}
                  </Text>
                ) : !trust.root_key_configured ? (
                  <Text size="xs" c="dimmed">未内置（本地构建需先配置 NXPANEL_ROOT_PUBLIC_KEY）</Text>
                ) : (
                  <Text size="xs" c="red">内置根公钥格式无效</Text>
                )}
              </Box>
              <Box>
                <Group justify="space-between" gap="xs">
                  <Text size="xs" c="dimmed">更新公钥</Text>
                  {trust.policy_sequence ? (
                    <Text size="xs" c="dimmed">
                      清单 #{trust.policy_sequence}
                      {trust.policy_expires_at ? ` · 有效期至 ${new Date(trust.policy_expires_at).toLocaleDateString()}` : ''}
                    </Text>
                  ) : null}
                </Group>
                {trust.update_keys && trust.update_keys.length > 0 ? (
                  <Stack gap={4} mt={2}>
                    {trust.update_keys.map((item) => (
                      <Group key={item.id} gap="xs" wrap="nowrap" align="flex-start">
                        <Text size="xs" ff="monospace" style={{ overflowWrap: 'anywhere', flex: 1 }}>
                          {item.id}:{item.public_key}
                        </Text>
                        {versionVerified && trust.verified_key_id === item.id && (
                          <Badge size="xs" color="green" variant="dot" style={{ flexShrink: 0 }}>本次签发</Badge>
                        )}
                      </Group>
                    ))}
                  </Stack>
                ) : (
                  <Text size="xs" c="dimmed">{checked ? '暂未获取到已验证的更新公钥' : '检查更新后显示'}</Text>
                )}
              </Box>
            </Stack>
          </Paper>
        </Accordion.Panel>
      </Accordion.Item>
    </Accordion>
  )
}

export function UpgradeNotes({ status, collapsed }: { status: UpgradeStatus; collapsed: boolean }) {
  const { body, release_url, published_at } = status
  if (!body && !release_url && !published_at) return null
  const title = (
    <Group justify="space-between" gap="xs" mr={collapsed ? 'xs' : undefined}>
      <Text fw={collapsed ? 500 : 600} size="sm">更新内容</Text>
      {published_at && <Text size="xs" c="dimmed">{new Date(published_at).toLocaleString()}</Text>}
    </Group>
  )
  const content = (
    <Stack gap="xs">
      {body && (
        <Paper withBorder p="sm">
          <Box tabIndex={0} role="region" aria-label="更新内容" style={{ maxHeight: 'min(24rem, 40dvh)', overflowY: 'auto' }}>
            <Text size="sm" style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>{body}</Text>
          </Box>
        </Paper>
      )}
      {release_url && <Anchor href={release_url} target="_blank" rel="noopener noreferrer" size="sm">查看发布说明</Anchor>}
    </Stack>
  )
  if (!collapsed) return <Stack gap="xs">{title}{content}</Stack>
  return (
    <Accordion styles={{ label: { paddingBlock: 8 } }}>
      <Accordion.Item value="notes">
        <Accordion.Control px={4} icon={<IconFileText size={16} />}>{title}</Accordion.Control>
        <Accordion.Panel>{content}</Accordion.Panel>
      </Accordion.Item>
    </Accordion>
  )
}
