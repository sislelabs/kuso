"use client"

import * as React from "react"

import { Input, inputClass } from "@/components/ui/input"
import { pasteLines } from "@/lib/paste-lines"
import { cn } from "@/lib/utils"

export type ValueElement = HTMLInputElement | HTMLTextAreaElement

export interface ValueFieldProps extends React.AriaAttributes {
  value: string
  onValueChange: (value: string, el: ValueElement | null) => void
  // Hides what is typed.
  secret?: boolean
  fieldRef?: React.RefObject<ValueElement | null>
  id?: string
  role?: string
  placeholder?: string
  disabled?: boolean
  autoFocus?: boolean
  autoComplete?: string
  className?: string
  onFocus?: () => void
  onBlur?: () => void
  onSelect?: () => void
  onKeyDown?: (e: React.KeyboardEvent<ValueElement>) => void
}

// ValueField edits a variable or secret. It is one line until the value has
// a line break (a PEM key, JSON), which a plain input would silently drop.
export function ValueField({
  value,
  onValueChange,
  secret = false,
  fieldRef,
  className,
  ...props
}: ValueFieldProps) {
  const own = React.useRef<ValueElement | null>(null)
  const ref = fieldRef ?? own
  const setRef = (el: ValueElement | null) => {
    ref.current = el
  }
  // Stays a text area after its last line break is deleted, so Enter keeps
  // meaning "new line" until the value is emptied.
  const [grown, setGrown] = React.useState(false)
  const lines = value.includes("\n") || (grown && value !== "")
  if (grown !== lines) setGrown(lines)

  const caret = React.useRef<number | null>(null)
  React.useLayoutEffect(() => {
    const at = caret.current
    if (at === null) return
    caret.current = null
    ref.current?.focus()
    ref.current?.setSelectionRange(at, at)
  })

  const shared = {
    ...props,
    value,
    spellCheck: false,
    onChange: (e: React.ChangeEvent<ValueElement>) => onValueChange(e.target.value, e.target),
  }
  if (lines) {
    return (
      <textarea
        {...shared}
        ref={setRef}
        rows={4}
        data-slot="input"
        className={cn(
          inputClass,
          className,
          "block h-auto max-h-64 min-h-20 resize-y overflow-auto py-1.5 whitespace-pre",
          secret && "[-webkit-text-security:disc]"
        )}
      />
    )
  }
  return (
    <Input
      {...shared}
      ref={setRef}
      type={secret ? "password" : "text"}
      className={className}
      onPaste={(e) => {
        const el = e.currentTarget
        const next = pasteLines(value, el.selectionStart ?? value.length, el.selectionEnd ?? value.length, e.clipboardData.getData("text"))
        if (!next) return
        e.preventDefault()
        caret.current = next.caret
        onValueChange(next.value, null)
      }}
    />
  )
}
