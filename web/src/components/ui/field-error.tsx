import * as React from "react"

import { cn } from "@/lib/utils"

/** The message under an invalid field; pair with useFieldErrors. */
function FieldError({ id, children, className }: { id: string; children?: React.ReactNode; className?: string }) {
  if (!children) return null
  return (
    <p id={id} role="alert" data-slot="field-error" className={cn("mt-1 text-xs text-[var(--danger)]", className)}>
      {children}
    </p>
  )
}

export { FieldError }
