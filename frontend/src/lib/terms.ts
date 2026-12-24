/* Enum values as words.

   The API speaks in codes (OPERATING_WC, CONTRA_ASSET, BANK_SLIP). Those are
   database vocabulary; showing them in a table is a leak, not a label. One
   dictionary so the translation cannot drift between pages. */

import type { Language } from "@/i18n"

type Terms = Record<Language, string>

const T = (en: string, cn: string, tw: string): Terms => ({ en, "zh-CN": cn, "zh-TW": tw })

export const TERMS: Record<string, Terms> = {
  // account types
  ASSET: T("Asset", "资产", "資產"),
  LIABILITY: T("Liability", "负债", "負債"),
  EQUITY: T("Equity", "股东权益", "股東權益"),
  REVENUE: T("Revenue", "收入", "收入"),
  EXPENSE: T("Expense", "费用", "費用"),

  // normal balance
  DEBIT: T("Debit", "借", "借"),
  CREDIT: T("Credit", "贷", "貸"),

  // fs categories
  CASH: T("Cash", "现金", "現金"),
  AR: T("Receivables", "应收", "應收"),
  PREPAY_TAX: T("Prepayments & input tax", "预付及进项税", "預付及進項稅"),
  INVENTORY: T("Inventory", "存货", "存貨"),
  FIXED_ASSET: T("Fixed assets", "固定资产", "固定資產"),
  CONTRA_ASSET: T("Contra asset", "对销资产", "對銷資產"),
  AP_ACCRUAL: T("Payables & accruals", "应付及应计", "應付及應計"),
  DEFERRED_REV: T("Deferred revenue", "递延收入", "遞延收入"),
  TAX_PAYABLE: T("Tax payable", "应交税费", "應交稅費"),
  DIRECTOR_LOAN: T("Director / owner account", "股东往来", "股東往來"),
  LONG_TERM_DEBT: T("Long-term debt", "长期借款", "長期借款"),
  OWNER_DRAWINGS: T("Owner drawings", "业主提取", "業主提取"),
  COGS: T("Cost of sales", "营业成本", "營業成本"),
  OPEX: T("Operating expenses", "营运费用", "營運費用"),
  DEPRECIATION: T("Depreciation", "折旧", "折舊"),
  TAX_EXPENSE: T("Income tax", "所得税", "所得稅"),

  // cash flow activity
  CASH_EQUIV: T("Cash equivalent", "现金等价物", "現金等價物"),
  OPERATING_WC: T("Operating", "营业活动", "營業活動"),
  NON_CASH: T("Non-cash", "非现金", "非現金"),
  INVESTING: T("Investing", "投资活动", "投資活動"),
  FINANCING: T("Financing", "筹资活动", "籌資活動"),

  // documents
  INVOICE: T("Invoice", "发票", "發票"),
  RECEIPT: T("Receipt", "收据", "收據"),
  BILL: T("Bill", "账单", "帳單"),
  BANK_SLIP: T("Bank slip", "银行水单", "銀行水單"),
  CONTRACT: T("Contract", "合同", "合約"),
  OTHER: T("Other", "其他", "其他"),

  // document status
  NEW: T("Open", "待处理", "待處理"),
  POSTED: T("Entered", "已转分錄", "已轉分錄"),
  VOID: T("Void", "已作废", "已作廢"),

  // period status
  FUTURE: T("Future", "未开启", "未開啟"),
  OPEN: T("Open", "开放", "開放"),
  SOFT_CLOSE: T("Soft close", "软关", "軟關"),
  HARD_CLOSE: T("Hard close", "硬关", "硬關"),
  LOCKED: T("Locked", "已封存", "已封存"),

  // voucher status
  DRAFT: T("Draft", "草稿", "草稿"),
  PENDING_CHECKER: T("Pending review", "待复核", "待複核"),
  AWAITING_CPA: T("Awaiting sign-off", "待签核", "待簽核"),
  REJECTED: T("Rejected", "已驳回", "已駁回"),
  REVERSED: T("Reversed", "已冲销", "已沖銷"),

  // entry layer
  OPERATIONAL: T("Operational", "日常", "日常"),
  AJE_MONTH_END: T("Month-end adjustment", "月末调整", "月末調整"),
  RJE_RECLASS: T("Reclassification", "重分类", "重分類"),
  REVERSAL: T("Reversal", "冲销", "沖銷"),
  OPENING: T("Opening", "期初", "期初"),

  // basis
  TEMPLATE: T("Template", "范本", "範本"),
  RECURRING: T("Recurring", "周期", "週期"),
  MATCHED: T("Matched", "配对", "配對"),
  EXTRACTED: T("Extracted", "抽取", "抽取"),
  JUDGEMENT: T("Judgement", "判断", "判斷"),
  MANUAL: T("Manual", "手动", "手動"),

  // counterparty type
  CUSTOMER: T("Customer", "客户", "客戶"),
  VENDOR: T("Vendor", "供应商", "供應商"),
  OWNER_DIRECTOR: T("Director / owner", "股东/董事", "股東/董事"),
  TAX_AUTHORITY: T("Tax authority", "税务机关", "稅務機關"),
  EMPLOYEE: T("Employee", "员工", "員工"),

  // accounting standards and places
  AASB_TIER2: T("AASB Tier 2", "AASB Tier 2", "AASB Tier 2"),
  AASB_TIER1: T("AASB Tier 1", "AASB Tier 1", "AASB Tier 1"),
  IFRS_SME: T("IFRS for SMEs", "IFRS for SMEs", "IFRS for SMEs"),
  IFRS: T("IFRS", "IFRS", "IFRS"),
  AU: T("Australia", "澳大利亚", "澳洲"),
  CN: T("Mainland China", "中国大陆", "中國大陸"),
  HK: T("Hong Kong", "香港", "香港"),
  SG: T("Singapore", "新加坡", "新加坡"),
  US: T("United States", "美国", "美國"),
  NZ: T("New Zealand", "新西兰", "紐西蘭"),

  // entity structure
  SOLE_PROPRIETOR: T("Sole proprietor", "个体工商户", "個體工商戶"),
  OPC_LIMITED: T("One-person company", "一人有限公司", "一人有限公司"),
  SME_CORP: T("Limited company", "有限公司", "有限公司"),
}

/** Display name for an API enum value. Unknown values fall through unchanged. */
export function term(value: string | null | undefined, lang: Language): string {
  if (!value) return "—"
  const entry = TERMS[value.toUpperCase()]
  return entry ? entry[lang] : value
}
