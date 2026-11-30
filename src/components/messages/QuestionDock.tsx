import { memo, useEffect, useRef, useState, type RefObject } from 'react'
import { useTranslate } from '../../i18n/index.js'
import type { UserMessage } from '../../services/chat/types.js'
import { useSearchPanel } from '../search/searchPanelState.js'
import styles from './QuestionDock.module.css'

const questionSelector = (id: string) => `[data-question-id="${CSS.escape(id)}"]`

export const QuestionDock = memo(function QuestionDock({
  questions,
  scrollRef,
}: {
  questions: UserMessage[]
  scrollRef: RefObject<HTMLDivElement | null>
}) {
  const t = useTranslate()
  const [activeId, setActiveId] = useState(questions.at(-1)?.id ?? '')
  const activeRef = useRef<HTMLButtonElement>(null)
  const searchPanelEntry = useSearchPanel((state) => state.entry)
  const questionIds = questions.map((question) => question.id).join('\n')

  useEffect(() => {
    const scroll = scrollRef.current
    if (!scroll || questions.length < 2) {
      return
    }
    let frame = 0
    const update = () => {
      cancelAnimationFrame(frame)
      frame = requestAnimationFrame(() => {
        const scrollRect = scroll.getBoundingClientRect()
        const readingLine = scrollRect.top + Math.min(180, scrollRect.height * 0.28)
        let current = questions[0]?.id ?? ''
        for (const question of questions) {
          const element = scroll.querySelector<HTMLElement>(questionSelector(question.id))
          if (element && element.getBoundingClientRect().top <= readingLine) {
            current = question.id
          } else {
            break
          }
        }
        setActiveId(current)
      })
    }
    update()
    scroll.addEventListener('scroll', update, { passive: true })
    window.addEventListener('resize', update)
    return () => {
      cancelAnimationFrame(frame)
      scroll.removeEventListener('scroll', update)
      window.removeEventListener('resize', update)
    }
  }, [questionIds, questions, scrollRef])

  useEffect(() => {
    activeRef.current?.scrollIntoView({ block: 'nearest' })
  }, [activeId])

  if (questions.length < 2 || searchPanelEntry) {
    return null
  }

  return (
    <nav className={styles.dock} aria-label={t('questionDockLabel')}>
      <div className={styles.list}>
        {questions.map((question) => {
          const active = question.id === activeId
          const text = question.content.trim() || question.files.map((file) => file.name).join('、')
          return (
            <button
              key={question.id}
              ref={active ? activeRef : undefined}
              type="button"
              className={active ? styles.active : undefined}
              title={text}
              aria-current={active ? 'location' : undefined}
              onClick={() => {
                const scroll = scrollRef.current
                const target = scroll?.querySelector<HTMLElement>(questionSelector(question.id))
                if (!scroll || !target) {
                  return
                }
                setActiveId(question.id)
                const scrollRect = scroll.getBoundingClientRect()
                const top = scroll.scrollTop + target.getBoundingClientRect().top - scrollRect.top - 8
                scroll.scrollTo({ top, behavior: 'smooth' })
              }}
            >
              <span>{text}</span>
              <i aria-hidden="true" />
            </button>
          )
        })}
      </div>
    </nav>
  )
})
