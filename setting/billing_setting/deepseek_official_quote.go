package billing_setting

import "time"

// DeepSeekOfficialQuote freezes a reference price and its peak/off-peak choice.
// Evaluate Expression with billingexpr.RunExpr[WithRequest] and divide its raw
// result by 1e6 to obtain Currency. Do not pass CNY quotes to wallet settlement.
type DeepSeekOfficialQuote struct {
	Expression     string    `json:"expression"`
	Currency       string    `json:"currency"`
	Version        string    `json:"version"`
	Tier           string    `json:"tier"`
	EffectiveFrom  time.Time `json:"effective_from"`
	EffectiveUntil time.Time `json:"effective_until"`
}

var deepSeekBeijing = time.FixedZone("Asia/Shanghai", 8*60*60)

// GetDeepSeekOfficialQuote returns only a verified native-currency reference.
// The date range is the catalog's supported window, not the provider's original
// launch date. Unknown historical prices or holiday years remain unknown.
// Prices: https://api-docs.deepseek.com/zh-cn/quick_start/pricing/
// Flash's current rates began 2026-09-10; this window starts after the
// 2026-11-18 server-tool fee removal, including the initial 24h history.
func GetDeepSeekOfficialQuote(model, currency string, at time.Time) (DeepSeekOfficialQuote, bool) {
	from := time.Date(2026, time.November, 19, 0, 0, 0, 0, deepSeekBeijing)
	until := time.Date(2028, time.January, 1, 0, 0, 0, 0, deepSeekBeijing)
	if (currency != "CNY" && currency != "USD") || at.Before(from) || !at.Before(until) {
		return DeepSeekOfficialQuote{}, false
	}

	local := at.In(deepSeekBeijing)
	// State Council holiday arrangements (including adjusted days off):
	// 2026: https://www.beijing.gov.cn/zhengce/zhengcefagui/202511/t20251104_4258873.html
	// 2027: https://chinajob.mohrss.gov.cn/h5/c/2026-11-09/635850.shtml
	// There are no remaining 2026 public holidays after this catalog starts.
	day := int(local.Month())*100 + local.Day()
	holiday := local.Year() == 2027 && ((day >= 101 && day <= 103) ||
		(day >= 205 && day <= 213) ||
		(day >= 403 && day <= 405) ||
		(day >= 501 && day <= 505) ||
		day == 609 || day == 915 ||
		(day >= 1001 && day <= 1007))
	// DeepSeek explicitly excludes weekends, including government makeup days.
	peak := !holiday && local.Weekday() >= time.Monday && local.Weekday() <= time.Friday &&
		((local.Hour() >= 9 && local.Hour() < 12) || (local.Hour() >= 14 && local.Hour() < 18))
	quote := DeepSeekOfficialQuote{
		Currency: currency, Version: "deepseek-official-2026-12-03",
		EffectiveFrom: from, EffectiveUntil: until, Tier: "off_peak",
	}
	if peak {
		quote.Tier = "peak"
	}

	switch model {
	case "deepseek-flash", "deepseek-v4-flash", "deepseek-v4-flash-vision-exp":
		if currency == "CNY" {
			quote.Expression = deepSeekFlashCNYOffPeak
			if peak {
				quote.Expression = deepSeekFlashCNYPeak
			}
		} else {
			quote.Expression = deepSeekFlashUSDOffPeak
			if peak {
				quote.Expression = deepSeekFlashUSDPeak
			}
		}
	case "deepseek-v4-pro":
		if currency == "CNY" {
			quote.Expression = deepSeekProCNYOffPeak
			if peak {
				quote.Expression = deepSeekProCNYPeak
			}
		} else {
			quote.Expression = deepSeekProUSDOffPeak
			if peak {
				quote.Expression = deepSeekProUSDPeak
			}
		}
	default:
		// Only direct APIs use these routing names. Server-side Search/Fetch
		// calls within a model response are free since 2026-11-18 12:00 CST.
		expression, ok := deepSeekOfficialCNYMeteredExpr[model]
		if !ok {
			return DeepSeekOfficialQuote{}, false
		}
		quote.Expression = expression
		if currency == "USD" {
			quote.Expression = builtinBillingExpr[model]
		}
		switch model {
		case "deepseek-files", "deepseek-ocr":
			quote.Tier = "page"
		case "deepseek-asr":
			quote.Tier = "second"
		case "deepseek-tts":
			quote.Tier = "character"
		default:
			quote.Tier = "request"
		}
	}
	return quote, true
}
