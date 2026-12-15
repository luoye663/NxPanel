import { useEffect, useRef, useState } from 'react'
import { withGatePrefix } from '@/api/gate'

const limit = 1000

export interface LogLineItem {
  id: number
  text: string
}

export function useLogStream(path: string) {
  const [activePath, setActivePath] = useState<string | null>(null)
  const [streamLines, setStreamLines] = useState<LogLineItem[]>([])
  const pending = useRef<LogLineItem[]>([])
  const nextId = useRef(1)
  const streaming = activePath === path

  function clear() {
    pending.current = []
    setStreamLines([])
  }

  useEffect(() => {
    setActivePath(null)
    clear()
  }, [path])

  useEffect(() => {
    if (!streaming) return
    const source = new EventSource(withGatePrefix(path))
    let frame: number | undefined
    function flush() {
      frame = undefined
      const batch = pending.current
      pending.current = []
      if (batch.length) setStreamLines((lines) => lines.concat(batch).slice(-limit))
    }
    // 同一帧的事件只更新一次。后台页面可能暂停动画帧，等待队列也必须有界。
    function onLine(event: MessageEvent<string>) {
      let line: unknown
      try {
        const parsed = JSON.parse(event.data) as { line?: unknown }
        line = parsed?.line
      } catch {
        return
      }
      if (typeof line !== 'string') return
      pending.current.push({ id: nextId.current++, text: line })
      if (pending.current.length >= limit * 2) pending.current = pending.current.slice(-limit)
      frame ??= requestAnimationFrame(flush)
    }
    source.addEventListener('line', onLine)
    source.onerror = () => source.close()
    return () => {
      source.removeEventListener('line', onLine)
      source.close()
      if (frame !== undefined) cancelAnimationFrame(frame)
      pending.current = []
    }
  }, [path, streaming])

  return {
    streaming, streamLines, clear,
    toggle: () => setActivePath(streaming ? null : path),
    stop: () => setActivePath(null),
  }
}
