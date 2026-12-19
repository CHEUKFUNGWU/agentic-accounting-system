/* ==========================================================================
   Label localisation — replaces the previous `cleanLabel()` phrase-patching.

   Why this file exists
   --------------------
   The API (and the offline fallback) return display strings, not keys:

     { "label": "Less: Operating & Admin Expenses (管理及營運費用)" }

   The old implementation ran ~27 chained `.replace()` calls over the Chinese
   half and treated *any* trailing parenthetical as the Chinese part. Both
   halves of that were broken:

     - `i18n.tsx` "Includes 0 custom AJE(s)" matched the pattern and rendered
       as "s", because the regex assumed `(...)` always wraps Chinese.
     - Whichever phrase was missing from the replace list leaked Traditional
       characters into a Simplified UI ("息税折舊攤銷前利潤").
     - `.replace(/業主/g, "股东/业主")` fired on text that already said 股東,
       producing "股東/股東/業主往來資金變動".

   What happens now
   ----------------
   1. The translation dictionaries are indexed in reverse at module load, so
      every known label resolves to a key and renders from the dictionary —
      the dictionary is the canonical map, there is no second list to drift.
   2. A small explicit alias table covers captions where the backend wording
      differs from the dictionary wording.
   3. Anything unknown falls back to a character-level script conversion, so a
      new backend label is at worst un-translated, never half-Traditional.
   4. In dev, unresolved labels are reported once on the console so the gap is
      visible instead of silent.
   ========================================================================== */

import { DICTIONARIES } from "../i18n";
import { pick, type Language, Translations } from "../i18n";

type LabelKey = keyof Translations;

const CJK = /[\u3400-\u9FFF\uF900-\uFAFF]/;

/* --------------------------------------------------------------------------
   Trad -> simp character map (fallback only).

   Kept as flat "繁简" pairs so it stays reviewable. Covering the domain
   vocabulary is enough: the primary path resolves through the dictionaries.
   -------------------------------------------------------------------------- */
const SCRIPT_PAIRS = [
  "亞亚倉仓個个們们備备債债價价儀仪億亿儉俭償偿兌兑別别刪删剛刚剝剥動动務务勝胜區区協协單单",
  "嚴严囑嘱圍围園园圖图團团報报場场墊垫壓压壘垒壞坏夠够奧奥寧宁審审寶宝對对導导屆届屬属島岛",
  "嶺岭帳账幣币幫帮幾几庫库廣广廳厅彌弥彎弯彙汇徹彻恆恒愛爱態态慶庆憑凭憲宪應应懷怀懸悬損损",
  "擇择據据擴扩攤摊數数於于時时會会東东條条業业標标檔档檢检權权歸归沖冲淨净準准潤润澤泽濕湿",
  "為为無无營营狀状獨独現现產产當当發发盤盘確确稅税稱称積积筆笔節节簽签籌筹約约紋纹級级細细",
  "結结統统網网線线編编總总罷罢與与舊旧蒼苍蘇苏蘭兰號号虧亏術术補补製制複复覆复計计訊讯記记",
  "註注試试詳详認认誤误說说調调請请證证讀读變变負负財财貨货責责買买貸贷費费資资賒赊賬账購购",
  "轉转辦办連连進进運运過过選选銀银銷销錄录錯错鍋锅鐘钟閉闭開开間间關关險险雖虽雙双雜杂雞鸡",
  "離离難难頁页項项預预額额類类飾饰餓饿餘余館馆餵喂駁驳騎骑驗验驚惊體体鬥斗魯鲁鮮鲜鳥鸟鳴鸣",
  "麗丽麥麦黃黄點点黨党齊齐齡龄",
];
const TRAD_TO_SIMP = new Map<string, string>();
for (const row of SCRIPT_PAIRS) {
  for (let i = 0; i < row.length; i += 2) {
    const trad = row[i];
    const simp = row[i + 1];
    if (!trad || !simp) continue;
    if (trad === simp) continue; // accidental duplicate, never override
    if (!TRAD_TO_SIMP.has(trad)) TRAD_TO_SIMP.set(trad, simp);
  }
}

/** Simplified -> Traditional, for the few zh-TW gaps. Pinned where 1:N. */
const SIMP_TO_TRAD = new Map<string, string>();
for (const [trad, simp] of TRAD_TO_SIMP) {
  if (!SIMP_TO_TRAD.has(simp)) SIMP_TO_TRAD.set(simp, trad);
}
// 账 has two Traditional forms; the app's zh-TW convention is the 貝 radical.
SIMP_TO_TRAD.set("账", "賬");

export function toSimplified(text: string): string {
  let out = "";
  for (const ch of text) out += TRAD_TO_SIMP.get(ch) ?? ch;
  return out;
}

export function toTraditional(text: string): string {
  let out = "";
  for (const ch of text) out += SIMP_TO_TRAD.get(ch) ?? ch;
  return out;
}

/* --------------------------------------------------------------------------
   Folding: turn any display string into a stable lookup token.
   -------------------------------------------------------------------------- */
const PUNCT =
  /[\s\u3000（）()【】\[\]「」『』：:；;，,。.、·・\-—–~～_/／\\|&＋+%＄$'"“”‘’]/g;

function fold(text: string): string {
  return text.replace(/[帳賬]/g, "账").replace(PUNCT, "").toLowerCase();
}

/** Drop accounting sign/lead-in markers so "加：X" and "Add back: X" still match a plain "X". */
function loosen(folded: string): string {
  return folded
    .replace(/^(加|减|增加|减少)/, "")
    .replace(/^(addback|add|less|plus|increase|decrease|net)/, "");
}

/**
 * Split "English (中文)" into its halves.
 * The parenthetical must actually contain Chinese — this is the fix for the
 * "Includes 0 custom AJE(s)" -> "s" data loss.
 */
function splitBilingual(raw: string): { en: string; zh: string } | null {
  const match = raw.match(/^(.*?)\s*[（(]([^（）()]*)[）)]\s*$/);
  if (!match) return null;
  const [, en, possibility] = match;
  if (!CJK.test(possibility)) return null;
  return { en: en.trim(), zh: possibility.trim() };
}

/* --------------------------------------------------------------------------
   Reverse index over the dictionaries.
   -------------------------------------------------------------------------- */
const EXACT = new Map<string, LabelKey>();
const LOOSE = new Map<string, LabelKey>();

for (const lang of ["zh-CN", "zh-TW", "en"] as const) {
  const dict = DICTIONARIES[lang];
  for (const key of Object.keys(dict) as LabelKey[]) {
    const value = dict[key];
    if (typeof value !== "string" || value.trim() === "") continue;
    const exact = fold(value);
    if (exact && !EXACT.has(exact)) EXACT.set(exact, key);
    const loose = loosen(exact);
    if (loose && !LOOSE.has(loose)) LOOSE.set(loose, key);
  }
}

/* --------------------------------------------------------------------------
   Explicit aliases: backend caption -> dictionary key.
   Only needed where the API wording differs from the dictionary wording.
   -------------------------------------------------------------------------- */
const ALIAS_SOURCE: Record<string, LabelKey> = {
  // P&L captions
  营业成本: "row_cogs",
  管理及营运费用: "row_opex",
  税息折旧摊销前利润: "row_ebitda",
  息税折旧摊销前利润: "row_ebitda",
  折旧及摊销: "row_depreciation",
  税前净利: "row_pbt",
  所得税费用提列: "row_tax",
  本期净利: "row_net_profit",
  "Less: Direct Cloud & API Cost of Sales": "row_cogs",
  // Balance sheet captions
  预付账款及留抵税额: "row_prepayments",
  预付款项及留抵税额: "row_prepayments",
  固定资产净值: "row_fixed_assets_net",
  应付股东董事往来款: "row_director_loan",
  应交税费: "row_tax_payable",
  // Cash flow captions
  应收及应付变动: "row_cfs_chg_ap",
  应收款项变动: "row_cfs_chg_ar",
  应收账款变动: "row_cfs_chg_ar",
  "Increase / Decrease in Accounts Receivable": "row_cfs_chg_ar",
  预付及留抵税额变动: "row_cfs_chg_prepay",
  应付及应计费用变动: "row_cfs_chg_ap",
  应交税费变动: "row_cfs_chg_tax",
};

const ALIASES = new Map<string, LabelKey>();
for (const [source, key] of Object.entries(ALIAS_SOURCE)) {
  const folded = fold(source);
  if (folded) ALIASES.set(folded, key);
}

/* --------------------------------------------------------------------------
   Schedule titles: a closed set keyed by reference.

   The API ships these titles in English only, so a Chinese CPA previously saw
   "Statutory Tax Statement (ATO Business Activity Statement ...)" in the
   middle of a Chinese ledger. The reference is the stable identifier, so the
   caption belongs here rather than in the payload.
   -------------------------------------------------------------------------- */
const SCHEDULE_TITLES: Record<string, Record<Language, string>> = {
  "A": {
    "zh-CN": "货币资金与银行调节",
    "zh-TW": "貨幣資金與銀行調節",
    en: "Cash & Bank Reconciliation",
  },
  "B": {
    "zh-CN": "应收账款及账龄分析",
    "zh-TW": "應收賬款及賬齡分析",
    en: "Accounts Receivable & Aging",
  },
  "C": {
    "zh-CN": "预付费用摊销与进项税额",
    "zh-TW": "預付費用攤銷與進項稅額",
    en: "Prepayments & Input VAT/GST",
  },
  "DD": {
    "zh-CN": "股东/董事往来与公私混用拆分",
    "zh-TW": "股東/董事往來與公私混用拆分",
    en: "Director's Loan & Owner Drawings",
  },
  "F": {
    "zh-CN": "固定资产及折旧明细",
    "zh-TW": "固定資產及折舊明細",
    en: "Fixed Assets & Depreciation",
  },
  "AA": {
    "zh-CN": "应付账款及月底应计费用",
    "zh-TW": "應付賬款及月底應計費用",
    en: "Accounts Payable & Accrued Expenses",
  },
  "CC": {
    "zh-CN": "法定税务申报",
    "zh-TW": "法定稅務申報",
    en: "Statutory Tax Return & Provision",
  },
  "EQ": {
    "zh-CN": "权益变动及留存收益",
    "zh-TW": "權益變動及留存收益",
    en: "Equity & Retained Earnings Roll-Forward",
  },
  "PL": {
    "zh-CN": "利润表汇总",
    "zh-TW": "損益表彙總",
    en: "Income Statement schedule",
  },
  "PL-10": {
    "zh-CN": "主营业务收入",
    "zh-TW": "主營業務收入",
    en: "Revenue schedule",
  },
  "PL-20": {
    "zh-CN": "营业成本",
    "zh-TW": "營業成本",
    en: "Cost of sales schedule",
  },
  "PL-40": {
    "zh-CN": "管理及营运费用",
    "zh-TW": "管理及營運費用",
    en: "Operating expenses schedule",
  },
};

/** Longest reference first, so "PL-10" wins over "PL". */
const SCHEDULE_KEYS = Object.keys(SCHEDULE_TITLES).sort((a, b) => b.length - a.length);

/**
 * Valid lead-schedule references, in index order.
 * The AJE form must not let a human free-type this: an adjustment that points
 * at a non-existent schedule breaks the audit trail the product exists to keep.
 */
export const SCHEDULE_REFS: readonly string[] = Object.keys(SCHEDULE_TITLES);

/** Caption for a reference the user picked from a list. */
export function statementRefLabel(statementRef: string, lang: Language): string {
  return SCHEDULE_TITLES[statementRef]?.[lang] ?? statementRef;
}

export function scheduleTitle(statementRef: string | undefined, fallback: string | undefined, lang: Language): string {
  if (statementRef) {
    const hit = SCHEDULE_KEYS.find((key) => statementRef === key || statementRef.startsWith(`${key}-`));
    if (hit) return SCHEDULE_TITLES[hit][lang];
  }
  return localizeLabel(fallback, lang);
}

/* --------------------------------------------------------------------------
   Statement destination (trial balance "报表归属" column).
   -------------------------------------------------------------------------- */
const DESTINATIONS: Record<string, LabelKey> = {
  BALANCE_SHEET: "dest_balance_sheet",
  BS: "dest_balance_sheet",
  INCOME_STATEMENT: "dest_income_statement",
  PL: "dest_income_statement",
  PNL: "dest_income_statement",
};

export function localizeDestination(value: string | undefined | null, lang: Language): string {
  if (!value) return "—";
  const enumKey = value.split(/[\s(/]/)[0].trim().toUpperCase();
  const key = DESTINATIONS[enumKey];
  if (key) return DICTIONARIES[lang][key];
  return localizeLabel(value, lang);
}

/* --------------------------------------------------------------------------
   Public resolver.
   -------------------------------------------------------------------------- */
const warned = new Set<string>();
const isDev = (() => {
  try {
    return Boolean(import.meta.env?.DEV);
  } catch {
    return false;
  }
})();

/**
 * Render an API-provided label in the requested language.
 *
 * Resolution order: exact dictionary hit -> alias -> loose dictionary hit ->
 * script conversion fallback. Never rewrites the text into a shorter string
 * and never throws.
 */
export function localizeLabel(raw: string | undefined | null, lang: Language): string {
  if (raw === null || raw === undefined) return "";
  const text = String(raw).trim();
  if (text === "") return "";

  const parts = splitBilingual(text);
  const candidates: string[] = [];
  if (parts) {
    candidates.push(fold(parts.zh), fold(parts.en), fold(text));
  } else {
    candidates.push(fold(text));
  }

  for (const candidate of candidates) {
    if (!candidate) continue;
    const alias = ALIASES.get(candidate);
    if (alias) return DICTIONARIES[lang][alias];
    const exact = EXACT.get(candidate);
    if (exact) return DICTIONARIES[lang][exact];
  }
  for (const candidate of candidates) {
    const loose = loosen(candidate);
    const hit = LOOSE.get(loose) ?? LOOSE.get(candidate);
    if (hit) return DICTIONARIES[lang][hit];
  }

  // Fallback: keep the text, just make the script consistent.
  let output: string;
  if (lang === "en") {
    output = parts && !CJK.test(parts.en) ? parts.en : text;
  } else if (parts) {
    output = parts.zh;
  } else {
    output = text;
  }
  output = lang === "zh-CN" ? toSimplified(output) : lang === "zh-TW" ? toTraditional(output) : output;

  if (isDev && !warned.has(text)) {
    warned.add(text);
    console.warn(
      `[i18n] Unmapped label rendered via script fallback: ${JSON.stringify(text)}\n` +
        `       Add a dictionary key or an alias in src/lib/labels.ts.`
    );
  }
  return output;
}

/**
 * Inline localisation for strings that live in the markup rather than in the
 * dictionary: L(lang, "English", "简体", "繁體").
 *
 * This used to be re-declared in every page file, which is how the interface
 * ended up in two scripts at once — one copy drifted and the others did not.
 */
export const L = (lang: Language, en: string, cn: string, tw: string): string =>
  pick(lang, { en, "zh-CN": cn, "zh-TW": tw })
