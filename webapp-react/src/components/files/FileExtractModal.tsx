import { Button, Group, Modal, Stack, Text, TextInput } from '@mantine/core'

interface FileExtractModalProps {
  opened: boolean
  archivePaths: string[]
  destDir: string
  submitting?: boolean
  onDestDirChange: (value: string) => void
  onClose: () => void
  onSubmit: () => void
}

export function FileExtractModal({ opened, archivePaths, destDir, submitting, onDestDirChange, onClose, onSubmit }: FileExtractModalProps) {
  const batch = archivePaths.length > 1
  return (
    <Modal opened={opened} onClose={onClose} title={batch ? '批量解压' : '解压文件'} size="md" closeOnClickOutside={false}>
      <Stack gap="md">
        {batch ? (
          <Text size="sm">已选择 {archivePaths.length} 个压缩包。将分别解压到同名子目录，重名时自动添加序号。</Text>
        ) : <TextInput label="压缩包" value={archivePaths[0] || ''} disabled />}
        <TextInput label={batch ? '目标父目录' : '解压到'} value={destDir} onChange={(event) => onDestDirChange(event.currentTarget.value)} placeholder="目标目录" />
        <Group justify="flex-end">
          <Button variant="default" onClick={onClose}>取消</Button>
          <Button loading={submitting} onClick={onSubmit}>开始解压</Button>
        </Group>
      </Stack>
    </Modal>
  )
}
