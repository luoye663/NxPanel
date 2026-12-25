import { useState } from 'react'

export interface FileClipboardState {
  mode: 'copy' | 'cut'
  paths: string[]
  sourceDir: string
  directories?: Set<string>
}

export function useFileClipboard() {
  const [clipboard, setClipboard] = useState<FileClipboardState | null>(null)

  return {
    clipboard,
    copy: (paths: string[], sourceDir: string) => setClipboard({ mode: 'copy', paths, sourceDir }),
    cut: (paths: string[], sourceDir: string, directories: Set<string>) => setClipboard({ mode: 'cut', paths, sourceDir, directories }),
    retain: (paths: string[]) => setClipboard((current) => current && paths.length ? { ...current, paths } : null),
    clearClipboard: () => setClipboard(null),
  }
}
