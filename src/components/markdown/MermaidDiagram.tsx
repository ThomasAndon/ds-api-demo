import { useTranslate } from '../../i18n/index.js'
import { memo, useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { useTheme } from '../../app/theme.js'
import { renderMermaid } from '../../services/markdown/mermaid.js'
import {
  IconCloseOutline16,
  IconDownloadOutline16,
  IconFullscreenOutline16,
} from '../base/icons.js'

const toSvgSource = (svg: string) =>
  svg.startsWith('<?xml') ? svg : `<?xml version="1.0" encoding="UTF-8"?>\n${svg}`

const createSvgUrl = (svg: string) =>
  URL.createObjectURL(new Blob([toSvgSource(svg)], { type: 'image/svg+xml;charset=utf-8' }))

const downloadSvg = (svg: string) => {
  const url = createSvgUrl(svg)
  const link = document.createElement('a')
  link.href = url
  link.download = 'mermaid-diagram.svg'
  link.click()
  setTimeout(() => URL.revokeObjectURL(url), 0)
}

const openSvgInNewTab = (svg: string) => {
  const url = createSvgUrl(svg)
  window.open(url, '_blank', 'noopener,noreferrer')
  // 新标签页加载 Blob 后不再依赖原页面；保留一段时间，避免慢设备尚未读取就释放。
  setTimeout(() => URL.revokeObjectURL(url), 60_000)
}

/** 流式绘制最新内容、保留上次有效图；回答结束后才显示渲染错误。 */
export const MermaidDiagram = memo(function MermaidDiagram({
  code,
  loading,
}: {
  code: string
  loading: boolean
}) {
  const t = useTranslate()
  const dark = useTheme() === 'dark'
  const [fullscreen, setFullscreen] = useState(false)
  const [result, setResult] = useState({ svg: '', failedCode: null as string | null })
  const latestCodeRef = useRef(code)
  latestCodeRef.current = code
  // 流式阶段从 ref 取最新文本，避免每个片段都取消绘制；结束后立即绘制完整内容。
  const finalCode = loading ? null : code

  useEffect(() => {
    let cancelled = false
    let timer: ReturnType<typeof setTimeout> | undefined
    let previousCode: string | undefined
    let displayedCode: string | undefined

    const draw = async (input: string) => {
      if (input === displayedCode || cancelled) {
        return
      }
      const svg = await renderMermaid(input, dark, () => cancelled)
      if (svg && !cancelled) {
        displayedCode = input
        setResult({ svg, failedCode: null })
      }
    }

    const renderLatest = async () => {
      const input = latestCodeRef.current
      if (input !== previousCode) {
        previousCode = input
        try {
          await draw(input)
        } catch {
          if (!cancelled) {
            if (loading) {
              // 流式片段的末行可能包含未完成的节点，仅绘制前面的完整行。
              const text = input.trimEnd()
              const lineEnd = Math.max(text.lastIndexOf('\n'), text.lastIndexOf('\r'))
              const prefix = text.slice(0, Math.max(0, lineEnd))
              // 已显示的内容覆盖当前前缀时保持图形。
              if (prefix && !displayedCode?.startsWith(prefix)) {
                try {
                  await draw(prefix)
                } catch {
                  // 前缀也可能尚未构成完整语法，保留已有图。
                }
              }
            } else {
              setResult({ svg: '', failedCode: input })
            }
          }
        }
      }
      // 当前帧结束后绘制最新片段，连续输入合并为一次绘制。
      if (!cancelled && loading) {
        timer = setTimeout(renderLatest, 100)
      }
    }

    void renderLatest()
    return () => {
      cancelled = true
      clearTimeout(timer)
    }
  }, [dark, loading, finalCode])

  useEffect(() => {
    if (!fullscreen) {
      return
    }
    const previousOverflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setFullscreen(false)
      }
    }
    document.addEventListener('keydown', onKeyDown)
    return () => {
      document.body.style.overflow = previousOverflow
      document.removeEventListener('keydown', onKeyDown)
    }
  }, [fullscreen])

  if (!code.trim() || !result.svg) {
    return (
      <div className="md-mermaid-status" role="status">
        {!loading && !code.trim()
          ? t('mermaidEmpty')
          : !loading && result.failedCode === code
            ? t('mermaidRenderFail')
            : t('mermaidLoading')}
      </div>
    )
  }

  const actions = (
    <div className="md-mermaid-actions">
      <button
        type="button"
        className="md-mermaid-action"
        aria-label={t('mermaidFullscreen')}
        title={t('mermaidFullscreen')}
        onClick={() => setFullscreen(true)}
      >
        <IconFullscreenOutline16 />
      </button>
      <button
        type="button"
        className="md-mermaid-action"
        aria-label={t('mermaidDownload')}
        title={t('mermaidDownload')}
        onClick={() => downloadSvg(result.svg)}
      >
        <IconDownloadOutline16 />
      </button>
      <button
        type="button"
        className="md-mermaid-action md-mermaid-action-text"
        aria-label={t('mermaidNewTab')}
        title={t('mermaidNewTab')}
        onClick={() => openSvgInNewTab(result.svg)}
      >
        {t('mermaidNewTab')}
      </button>
    </div>
  )

  return (
    <>
      <div className="md-mermaid-viewer">
        {actions}
        <div className="md-mermaid-diagram" dangerouslySetInnerHTML={{ __html: result.svg }} />
      </div>
      {fullscreen
        ? createPortal(
            <div
              className="md-mermaid-fullscreen"
              role="dialog"
              aria-modal="true"
              aria-label={t('mermaidFullscreenTitle')}
              onMouseDown={(event) => event.target === event.currentTarget && setFullscreen(false)}
            >
              <div className="md-mermaid-fullscreen-header">
                <span>{t('mermaidFullscreenTitle')}</span>
                <div className="md-mermaid-fullscreen-actions">
                  <button
                    type="button"
                    className="md-mermaid-action"
                    aria-label={t('mermaidDownload')}
                    title={t('mermaidDownload')}
                    onClick={() => downloadSvg(result.svg)}
                  >
                    <IconDownloadOutline16 />
                  </button>
                  <button
                    type="button"
                    className="md-mermaid-action md-mermaid-action-text"
                    aria-label={t('mermaidNewTab')}
                    title={t('mermaidNewTab')}
                    onClick={() => openSvgInNewTab(result.svg)}
                  >
                    {t('mermaidNewTab')}
                  </button>
                  <button
                    type="button"
                    className="md-mermaid-action"
                    aria-label={t('close')}
                    title={t('close')}
                    autoFocus
                    onClick={() => setFullscreen(false)}
                  >
                    <IconCloseOutline16 />
                  </button>
                </div>
              </div>
              <div
                className="md-mermaid-fullscreen-diagram"
                dangerouslySetInnerHTML={{ __html: result.svg }}
              />
            </div>,
            document.body
          )
        : null}
    </>
  )
})
