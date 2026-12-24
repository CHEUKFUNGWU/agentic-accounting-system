import { clsx, type ClassValue } from "clsx"
import { extendTailwindMerge } from "tailwind-merge"

/* The legacy token names (text-micro, text-ink-3) are aliases for shadcn tokens.
   tailwind-merge has to be told they are a size scale and a colour, otherwise it
   treats text-micro as a colour and silently drops it whenever a colour follows
   in the same class list. */
const twMerge = extendTailwindMerge({
  extend: {
    classGroups: {
      "font-size": [{ text: ["micro", "meta", "ui", "read", "head", "page", "figure"] }],
      "text-color": [{ text: ["ink", "ink-2", "ink-3", "paper", "paper-2", "canvas", "ok", "warn", "risk"] }],
    },
  },
})

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs))
}

/** Accounting display: negatives in parentheses, never a minus sign. */
export function money(value: unknown): string {
  const n = typeof value === "string" ? Number(value) : typeof value === "number" ? value : NaN
  if (!Number.isFinite(n)) return "—"
  const body = Math.abs(n).toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 })
  return n < 0 ? `(${body})` : body
}

export function moneyPlain(value: unknown): string {
  const n = typeof value === "string" ? Number(value) : typeof value === "number" ? value : NaN
  if (!Number.isFinite(n)) return "—"
  return n.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 })
}
