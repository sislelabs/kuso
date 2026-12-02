"use client"

import * as React from "react"
import { Popover as PopoverPrimitive } from "@base-ui/react/popover"

import { cn } from "@/lib/utils"

function Popover({ ...props }: PopoverPrimitive.Root.Props) {
  return <PopoverPrimitive.Root data-slot="popover" {...props} />
}

function PopoverTrigger({ ...props }: PopoverPrimitive.Trigger.Props) {
  return <PopoverPrimitive.Trigger data-slot="popover-trigger" {...props} />
}

// A popover is a dialog to assistive tech and needs a name. Unless it has a
// PopoverTitle or its own label, it takes its trigger's.
function NamedByTrigger() {
  const ref = React.useRef<HTMLSpanElement>(null)
  React.useEffect(() => {
    const popup = ref.current?.closest<HTMLElement>('[data-slot="popover-content"]')
    if (!popup || popup.hasAttribute("aria-labelledby")) return
    const trigger = document.querySelector<HTMLElement>(`[aria-controls="${CSS.escape(popup.id)}"]`)
    const name = trigger?.getAttribute("aria-label") ?? trigger?.textContent?.trim()
    if (name) popup.setAttribute("aria-label", name)
  }, [])
  return <span ref={ref} hidden />
}

// Arrow keys move between a popover's buttons and links, as in a menu;
// fields and widgets that own their arrows keep them.
const ARROW_OWNERS =
  'input, textarea, select, [contenteditable="true"], [role="radiogroup"], [role="radio"], [role="tablist"], [role="listbox"], [role="combobox"], [role="grid"], [role="slider"], [role="menu"], [cmdk-root]'
const ARROW_STOPS = 'button:not([disabled]), a[href], [role="menuitem"]:not([aria-disabled="true"])'

function moveByArrow(e: React.KeyboardEvent<HTMLElement>) {
  if (e.defaultPrevented || e.altKey || e.ctrlKey || e.metaKey) return
  if (!["ArrowDown", "ArrowUp", "Home", "End"].includes(e.key)) return
  const target = e.target instanceof Element ? e.target : null
  if (target?.closest(ARROW_OWNERS)) return
  const items = Array.from(e.currentTarget.querySelectorAll<HTMLElement>(ARROW_STOPS)).filter(
    (el) => el.tabIndex >= 0 && el.getClientRects().length > 0 && !el.closest(ARROW_OWNERS),
  )
  if (items.length < 2) return
  const i = items.indexOf(document.activeElement as HTMLElement)
  const to =
    e.key === "Home" ? 0
    : e.key === "End" ? items.length - 1
    : e.key === "ArrowDown" ? (i + 1) % items.length
    : i < 0 ? items.length - 1
    : (i - 1 + items.length) % items.length
  e.preventDefault()
  items[to].focus()
}

function PopoverContent({
  className,
  align = "center",
  alignOffset = 0,
  side = "bottom",
  sideOffset = 4,
  anchor,
  children,
  onKeyDown,
  ...props
}: PopoverPrimitive.Popup.Props &
  Pick<
    PopoverPrimitive.Positioner.Props,
    "align" | "alignOffset" | "side" | "sideOffset" | "anchor"
  >) {
  return (
    <PopoverPrimitive.Portal>
      <PopoverPrimitive.Positioner
        align={align}
        alignOffset={alignOffset}
        side={side}
        sideOffset={sideOffset}
        anchor={anchor}
        className="isolate z-50"
      >
        <PopoverPrimitive.Popup
          data-slot="popover-content"
          className={cn(
            "z-50 flex w-72 origin-(--transform-origin) flex-col gap-2.5 rounded-lg border border-[var(--border-default)] bg-popover p-2.5 text-sm text-popover-foreground shadow-[var(--shadow-lg),var(--highlight)] outline-hidden duration-100 data-[side=bottom]:slide-in-from-top-2 data-[side=inline-end]:slide-in-from-left-2 data-[side=inline-start]:slide-in-from-right-2 data-[side=left]:slide-in-from-right-2 data-[side=right]:slide-in-from-left-2 data-[side=top]:slide-in-from-bottom-2 data-open:animate-in data-open:fade-in-0 data-open:zoom-in-95 data-closed:animate-out data-closed:fade-out-0 data-closed:zoom-out-95",
            className
          )}
          onKeyDown={(e) => {
            onKeyDown?.(e)
            moveByArrow(e)
          }}
          {...props}
        >
          {children}
          {!props["aria-label"] && !props["aria-labelledby"] && <NamedByTrigger />}
        </PopoverPrimitive.Popup>
      </PopoverPrimitive.Positioner>
    </PopoverPrimitive.Portal>
  )
}

function PopoverHeader({ className, ...props }: React.ComponentProps<"div">) {
  return (
    <div
      data-slot="popover-header"
      className={cn("flex flex-col gap-0.5 text-sm", className)}
      {...props}
    />
  )
}

function PopoverTitle({ className, ...props }: PopoverPrimitive.Title.Props) {
  return (
    <PopoverPrimitive.Title
      data-slot="popover-title"
      className={cn("font-semibold tracking-tight", className)}
      {...props}
    />
  )
}

function PopoverDescription({
  className,
  ...props
}: PopoverPrimitive.Description.Props) {
  return (
    <PopoverPrimitive.Description
      data-slot="popover-description"
      className={cn("text-muted-foreground", className)}
      {...props}
    />
  )
}

export {
  Popover,
  PopoverContent,
  PopoverDescription,
  PopoverHeader,
  PopoverTitle,
  PopoverTrigger,
}
