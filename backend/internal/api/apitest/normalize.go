package apitest

import (
	"regexp"
	"sort"
	"strings"
)

// Rules are the per-case normalizer switches recorded in a fixture's "rules"
// object. The zero value switches both opt-in rules off; DefaultRules is the
// generator's default (outbox_status and tax_credit_box on).
type Rules struct {
	// VoucherNumber (R10, opt-in): the voucher_no key and both voucher number
	// forms are placeholders. Flow cases opt in because the BL-36 owner
	// decision moved number allocation from draft (記-YYYY-MM-NNNN) to posting
	// (JV-YYYY-NNNN); bl36_* keeps the draft number verbatim.
	VoucherNumber bool `json:"voucher_number"`
	// ReportingPack (R11, opt-in): drop the reporting_pack key of a response.
	ReportingPack bool `json:"reporting_pack"`
	// OutboxStatus (R7, opt-out): the status of an outbox event whose type has
	// a webhook subscriber is a placeholder; whether a local port answers is
	// an environment property, not a contract. bl24_* opts out.
	OutboxStatus bool `json:"outbox_status"`
	// TaxCreditBox (R9, opt-out): the input-tax credit boxes the reference
	// fabricates from the prepayment balance (BL-20) are placeholders.
	// bl20_* opts out to keep the defect verbatim.
	TaxCreditBox bool `json:"tax_credit_box"`
}

// DefaultRules returns the generator's default switches.
func DefaultRules() Rules { return Rules{OutboxStatus: true, TaxCreditBox: true} }

// Normalize applies the default rules to a JSON-shaped value (objects as
// map[string]any, arrays as []any, numbers as json.Number). It returns a new
// tree; scalars other than strings pass through untouched, so no number is
// ever parsed.
func Normalize(v any) any { return NormalizeWith(v, DefaultRules(), "") }

// NormalizeWith applies rules to a JSON-shaped value, replacing every volatile
// string by a placeholder. dataDir ("" to skip R5) is the case data directory
// whose stored paths are placeholders.
//
// It is rule-for-rule the Go half of the normalizer in
// backend/tools/gen_rest_fixtures.py (rules R1-R11 there); keep both in
// step.
//
//	R1  a string that is a UUID -> "<uuid>", except the reference's fixed
//	    identity UUIDs (FIXED_UUIDS); UUIDs inside a longer string are
//	    replaced in place.
//	R2  ^(JE|LC|AUD|INV|BILL|FA|AGT)-[0-9A-Fa-f]{6,}$ -> "<id>";
//	    AJE-<8 hex> -> "<aje-id>"; AJE-YYYY-MM-<8 hex> -> "<aje-voucher-no>";
//	    each form also inside a longer string, at a non-alphanumeric boundary.
//	R3  by key: hash, previousHash, entry_hash, prev_entry_hash, csrf_hash,
//	    sessionId, credentialId -> "<hash>"; csrfToken -> "<token>"; sha256
//	    inside an evidence record of kind "reversal_of" -> "<hash>" (strings
//	    only; null stays null).
//	R4  by key: stored_name -> "<stored>".
//	R5  a string starting with dataDir -> "<path>".
//	R6  set-cookie (NormalizeSetCookie).
//	R7  outbox event status -> "<outbox-status>" for subscribed event types
//	    (opt-out).
//	R8  file_size_bytes, file_size_formatted, backup_size_bytes -> "<size>";
//	    app_platform -> "<platform>" (the host OS that served the request);
//	    the timestamp of a BACKUP_CREATED response -> "<timestamp>".
//	R9  fabricated input-tax credit box -> "<tax-credit>" (opt-out).
//	R10 voucher_no key -> "<voucher-no>"; 記-YYYY-MM-NNNN, JV-YYYY-NNNN and
//	    the period form JV-YYYY-MM-NNNN / JV-YYYY-Qn-NNNN (SRC-0033), whole
//	    or embedded (opt-in).
//	R11 the reporting_pack key is dropped (opt-in).
func NormalizeWith(v any, rules Rules, dataDir string) any {
	switch x := v.(type) {
	case map[string]any:
		return normalizeObject(x, rules, dataDir)
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = NormalizeWith(item, rules, dataDir)
		}
		return out
	case string:
		return normalizeString(x, rules, dataDir)
	}
	return v
}

func normalizeObject(value map[string]any, rules Rules, dataDir string) map[string]any {
	isEvent := hasKey(value, "event_id") && hasKey(value, "event_type") && hasKey(value, "status")
	backup := value["status"] == "BACKUP_CREATED"
	out := make(map[string]any, len(value))
	for key, item := range value {
		_, isStr := item.(string)
		switch {
		case rules.OutboxStatus && isEvent && key == "status" && subscribedEventTypes[asString(value["event_type"])]:
			out[key] = "<outbox-status>"
		case backup && key == "timestamp":
			out[key] = "<timestamp>"
		case rules.TaxCreditBox && key == "amount" && fabricatedCreditBoxes[asString(value["item"])]:
			out[key] = "<tax-credit>"
		case sizeKeys[key]:
			out[key] = "<size>"
		case key == "app_platform" && isStr:
			out[key] = "<platform>"
		case hashKeys[key] && isStr:
			out[key] = "<hash>"
		case key == "sha256" && value["kind"] == "reversal_of" && isStr:
			out[key] = "<hash>"
		case key == "csrfToken" && isStr:
			out[key] = "<token>"
		case key == "stored_name" && isStr:
			out[key] = "<stored>"
		case rules.ReportingPack && key == "reporting_pack":
			// dropped, whatever the value
		case rules.VoucherNumber && key == "voucher_no":
			out[key] = "<voucher-no>"
		default:
			out[key] = NormalizeWith(item, rules, dataDir)
		}
	}
	if rules.TaxCreditBox {
		if boxes, ok := out["filing_boxes"].(map[string]any); ok {
			for name := range fabricatedCreditBoxes {
				if _, exists := boxes[name]; exists {
					boxes[name] = "<tax-credit>"
				}
			}
		}
	}
	return out
}

func normalizeString(value string, rules Rules, dataDir string) string {
	if dataDir != "" && strings.HasPrefix(value, dataDir) {
		return "<path>"
	}
	if uuidRe.MatchString(value) && !fixedUUIDs[value] {
		return "<uuid>"
	}
	if idRe.MatchString(value) {
		return "<id>"
	}
	if ajeIDRe.MatchString(value) {
		return "<aje-id>"
	}
	if ajeNoRe.MatchString(value) {
		return "<aje-voucher-no>"
	}
	if rules.VoucherNumber && voucherNoRe.MatchString(value) {
		return "<voucher-no>"
	}
	out := embedUUIDRe.ReplaceAllStringFunc(value, func(m string) string {
		if fixedUUIDs[m] {
			return m
		}
		return "<uuid>"
	})
	out = replaceBounded(out, embedIDRe, func(string) string { return "<id>" })
	out = replaceBounded(out, embedAJERe, func(m string) string {
		if strings.Contains(m[len("AJE-"):len(m)-8], "-") {
			return "<aje-voucher-no>"
		}
		return "<aje-id>"
	})
	if rules.VoucherNumber {
		// BL-36: drafts carry a draft id, not a voucher number, so the
		// reference's number slot renders as None in draft-state refusals.
		// The slot is the same voucher-no position the reference normalizes.
		out = strings.ReplaceAll(out, "憑證 None ", "憑證 <voucher-no> ")
		out = strings.ReplaceAll(out, "沖銷 None：", "沖銷 <voucher-no>：")
		out = strings.ReplaceAll(out, "None.voucher", "<voucher-no>.voucher")
		out = embedVoucherNoRe.ReplaceAllString(out, "<voucher-no>")
	}
	return out
}

// NormalizeSetCookie is R6: the aas_session value becomes "<token>", attribute
// names are lower-cased, the expires value becomes "<date>" (the real clock
// stamps a deleted cookie), the SameSite value is lower-cased and the
// attributes are sorted. Only the first Set-Cookie header of a response is
// recorded.
func NormalizeSetCookie(header string) string {
	name, value, attrs := parseSetCookie(header)
	parts := make([]string, 0, len(attrs))
	for _, a := range attrs {
		switch {
		case a.key == "expires":
			parts = append(parts, "expires=<date>")
		case a.key == "samesite" && a.hasValue:
			parts = append(parts, "samesite="+strings.ToLower(a.value))
		case a.hasValue:
			parts = append(parts, a.key+"="+a.value)
		default:
			parts = append(parts, a.key)
		}
	}
	sort.Strings(parts)
	if name == "aas_session" {
		value = "<token>"
	}
	return strings.Join(append([]string{name + "=" + value}, parts...), "; ")
}

type cookieAttr struct {
	key, value string
	hasValue   bool
}

// parseSetCookie splits "name=value; Attr; attr=v" into its parts. Attribute
// names are lower-cased, like the reference's cookie parser.
func parseSetCookie(header string) (name, value string, attrs []cookieAttr) {
	first, rest, _ := strings.Cut(header, ";")
	name, value, _ = strings.Cut(strings.TrimSpace(first), "=")
	value = strings.Trim(value, `"`)
	for _, part := range strings.Split(rest, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, val, sep := strings.Cut(part, "=")
		attrs = append(attrs, cookieAttr{key: strings.ToLower(strings.TrimSpace(key)), value: strings.TrimSpace(val), hasValue: sep})
	}
	return name, value, attrs
}

// replaceBounded replaces every match of re whose neighbours are not ASCII
// alphanumerics — the Go stand-in for Python's (?<![0-9A-Za-z])...(?![0-9A-Za-z]).
func replaceBounded(s string, re *regexp.Regexp, repl func(string) string) string {
	locs := re.FindAllStringIndex(s, -1)
	if len(locs) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		if loc[0] > 0 && isAlnumASCII(s[loc[0]-1]) {
			continue
		}
		if loc[1] < len(s) && isAlnumASCII(s[loc[1]]) {
			continue
		}
		b.WriteString(s[last:loc[0]])
		b.WriteString(repl(s[loc[0]:loc[1]]))
		last = loc[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

func isAlnumASCII(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func asString(v any) string {
	s, _ := v.(string)
	return s
}

func hasKey(m map[string]any, key string) bool {
	_, ok := m[key]
	return ok
}

// FIXED_UUIDS are the reference's fixed identity UUIDs (mcp_server.PRINCIPALS
// and the all-zero system id): constants, not volatility.
var fixedUUIDs = map[string]bool{
	"aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaa0001": true,
	"aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaa0002": true,
	"bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbb0001": true,
	"dddddddd-dddd-dddd-dddd-dddddddd0001": true,
	"eeeeeeee-eeee-eeee-eeee-eeeeeeee0001": true,
	"eeeeeeee-eeee-eeee-eeee-eeeeeeee0002": true,
	"eeeeeeee-eeee-eeee-eeee-eeeeeeee0003": true,
	"eeeeeeee-eeee-eeee-eeee-eeeeeeee0004": true,
	"eeeeeeee-eeee-eeee-eeee-eeeeeeee0005": true,
	"eeeeeeee-eeee-eeee-eeee-eeeeeeee0006": true,
	"eeeeeeee-eeee-eeee-eeee-eeeeeeee0007": true,
	"eeeeeeee-eeee-eeee-eeee-eeeeeeee0008": true,
	"ffffffff-ffff-ffff-ffff-ffffffff0001": true,
	"00000000-0000-0000-0000-000000000000": true,
}

const uuidPattern = `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`

var (
	uuidRe           = regexp.MustCompile(`^` + uuidPattern + `$`)
	embedUUIDRe      = regexp.MustCompile(uuidPattern)
	idRe             = regexp.MustCompile(`^(JE|LC|AUD|INV|BILL|FA|AGT)-[0-9A-Fa-f]{6,}$`)
	embedIDRe        = regexp.MustCompile(`(?:JE|LC|AUD|INV|BILL|FA|AGT)-[0-9A-Fa-f]{6,}`)
	ajeIDRe          = regexp.MustCompile(`^AJE-[0-9A-Fa-f]{8}$`)
	ajeNoRe          = regexp.MustCompile(`^AJE-[0-9]{4}-[0-9]{2}-[0-9A-Fa-f]{8}$`)
	embedAJERe       = regexp.MustCompile(`AJE-(?:[0-9]{4}-[0-9]{2}-[0-9A-Fa-f]{8}|[0-9A-Fa-f]{8})`)
	voucherNoRe      = regexp.MustCompile(`^(?:記-[0-9]{4}-[0-9]{2}-[0-9]{4}|JV-[0-9]{4}-(?:[0-9]{2}-|Q[1-4]-)?[0-9]{4})$`)
	embedVoucherNoRe = regexp.MustCompile(`記-[0-9]{4}-[0-9]{2}-[0-9]{4}|JV-[0-9]{4}-(?:[0-9]{2}-|Q[1-4]-)?[0-9]{4}`)
)

var hashKeys = map[string]bool{
	"hash": true, "previousHash": true, "entry_hash": true, "prev_entry_hash": true,
	"csrf_hash": true, "sessionId": true, "credentialId": true,
}

var sizeKeys = map[string]bool{
	"file_size_bytes": true, "file_size_formatted": true, "backup_size_bytes": true,
}

// subscribedEventTypes are the event types with a webhook subscriber in the
// reference's default agent team (orchestrator/event_bus.py).
var subscribedEventTypes = map[string]bool{
	"invoice.received": true, "bank_feed.imported": true, "period.soft_closed": true,
	"proposal.pending_checker": true, "journal.posted": true,
}

// fabricatedCreditBoxes are the input-tax credit boxes the reference derives
// from the prepayment balance (core/reporting.py, BL-20).
var fabricatedCreditBoxes = map[string]bool{
	"1B GST Credits on Purchases (Input GST)": true,
	"金稅四期已勾稽進項稅額":                             true,
	"Box 7 Input Tax Refund Claimed":          true,
	"Recoverable Input VAT":                   true,
}
