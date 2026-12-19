/* ==========================================================================
   Amount formatting — single source of truth.

   Replaces the seven copy-pasted `fmt()` helpers that each crashed or
   misbehaved on the same inputs:

     - `null` / `undefined` account balances (a schedule with no subledger
       source is NOT zero — it is "not performed") used to throw
       `Cannot read properties of null (reading 'toLocaleString')` and took
       the whole app down with it.
     - `isNaN(null) === false`, so a null slipped past the existing guard.
     - Backend sends fixed-point strings such as "1800.0000" straight into
       `<input value>`; nobody types four decimal places.

   Accounting conventions kept deliberately:
     - negatives render as (1,234.00), never -1,234.00
     - zero renders as "—" in trial balances (a zero balance is not a number
       you read, it is an empty cell)
   ========================================================================== */

/** Placeholder for "no value". Distinct from 0.00 on purpose. */
export const NO_VALUE = "—";

/**
 * Parse an amount coming from the API (string | number | null | undefined).
 * Returns null when there is genuinely no value, so callers must decide how
 * to present the absence instead of silently rendering 0.00.
 */
export function parseAmount(value: unknown): number | null {
  if (value === null || value === undefined) return null;
  if (typeof value === "number") return Number.isFinite(value) ? value : null;
  if (typeof value !== "string") return null;
  const trimmed = value.trim();
  if (trimmed === "") return null;
  const n = Number(trimmed);
  return Number.isFinite(n) ? n : null;
}

export interface FormatAmountOptions {
  /** Render negatives in parentheses (default, accounting style). */
  accountingNegative?: boolean;
  /** Render an exact zero as the no-value placeholder. */
  blankZero?: boolean;
  /** Skip the thousands separator. */
  plain?: boolean;
  /** Force a leading sign instead of parentheses. */
  signed?: boolean;
}

const DECIMALS = 2;

function group(n: number, plain: boolean): string {
  return n.toLocaleString(plain ? "en-US" : undefined, {
    minimumFractionDigits: DECIMALS,
    maximumFractionDigits: DECIMALS,
    useGrouping: !plain,
  });
}

/**
 * Format an amount for display. Never throws, never returns "null" or "NaN".
 */
export function fmtAmount(value: unknown, options: FormatAmountOptions = {}): string {
  const { accountingNegative = true, blankZero = false, plain = false, signed = false } = options;
  const n = parseAmount(value);
  if (n === null) return NO_VALUE;
  if (n === 0 && blankZero) return NO_VALUE;

  if (n < 0) {
    const body = group(Math.abs(n), plain);
    if (signed) return `-${body}`;
    return accountingNegative ? `(${body})` : `-${body}`;
  }
  return group(n, plain);
}

/** Was a value actually supplied? Drives "not performed" states. */
export function hasAmount(value: unknown): boolean {
  return parseAmount(value) !== null;
}

/**
 * Normalise a fixed-point API amount for use inside a form input:
 * "1800.0000" -> "1800.00", "" -> "", garbage -> "".
 * Trailing zeros beyond 2dp are dropped, thousands separators are kept out of
 * the value so the input stays parseable.
 */
export function toAmountInput(value: unknown): string {
  const n = parseAmount(value);
  if (n === null) return "";
  const rounded = Math.round(n * 100) / 100;
  return rounded.toFixed(DECIMALS);
}

/** Clean up whatever the user typed or pasted into an amount field. */
export function sanitizeAmountInput(raw: string): string {
  const cleaned = raw
    .replace(/[，,\s]/g, "")
    .replace(/[（(]\s*([0-9.]+)\s*[)）]/, "-$1")
    .replace(/[^\d.\-]/g, "");
  if (cleaned === "" || cleaned === "-") return cleaned;
  const negative = cleaned.startsWith("-");
  const digits = cleaned.replace(/-/g, "");
  const [intPart = "", ...rest] = digits.split(".");
  const decimals = rest.join("").slice(0, DECIMALS);
  return `${negative ? "-" : ""}${intPart}${rest.length ? `.${decimals}` : ""}`;
}

/** Percentage label straight from the API ("84.0%") with a safe fallback. */
export function fmtPercent(value: unknown): string {
  if (typeof value === "string" && value.trim() !== "") return value;
  const n = parseAmount(value);
  if (n === null) return NO_VALUE;
  return `${n.toFixed(1)}%`;
}
