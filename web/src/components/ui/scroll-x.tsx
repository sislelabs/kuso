"use client"

import * as React from "react"

import { cn } from "@/lib/utils"

/** The box around a wide table. While the content is wider than the box it
 *  is a named, focusable region (so arrow keys scroll it) and its right
 *  edge fades to say there is more. */
function ScrollX({
  label,
  className,
  children,
}: {
  label: string
  className?: string
  children: React.ReactNode
}) {
  const ref = React.useRef<HTMLDivElement>(null)
  const [overflow, setOverflow] = React.useState(false)
  const [more, setMore] = React.useState(false)

  React.useEffect(() => {
    const el = ref.current
    if (!el) return
    const measure = () => {
      setOverflow(el.scrollWidth > el.clientWidth + 1 || el.scrollHeight > el.clientHeight + 1)
      setMore(el.scrollLeft + el.clientWidth < el.scrollWidth - 1)
    }
    measure()
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    if (el.firstElementChild) ro.observe(el.firstElementChild)
    el.addEventListener("scroll", measure, { passive: true })
    return () => {
      ro.disconnect()
      el.removeEventListener("scroll", measure)
    }
  }, [])

  return (
    <div
      ref={ref}
      data-slot="scroll-x"
      tabIndex={overflow ? 0 : undefined}
      role={overflow ? "region" : undefined}
      aria-label={overflow ? label : undefined}
      className={cn(
        "relative w-full overflow-x-auto focus-visible:outline-offset-[-2px]",
        more && "[mask-image:linear-gradient(to_right,#000_calc(100%-2rem),transparent)]",
        className
      )}
    >
      {children}
    </div>
  )
}

export { ScrollX }
