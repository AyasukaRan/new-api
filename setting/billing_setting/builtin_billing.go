package billing_setting

import "github.com/QuantumNous/new-api/constant"

// deepSeekPeak is DeepSeek's peak window: Monday to Friday, 09:00-12:00 and
// 14:00-18:00 Beijing time. The Chinese public holidays DeepSeek bills
// off-peak are not known in advance and bill at peak here.
const deepSeekPeak = `weekday("Asia/Shanghai") >= 1 && weekday("Asia/Shanghai") <= 5 && ((hour("Asia/Shanghai") >= 9 && hour("Asia/Shanghai") < 12) || (hour("Asia/Shanghai") >= 14 && hour("Asia/Shanghai") < 18))`

const (
	deepSeekFlashUSDPeak    = `tier("peak", p * 0.3 + cr * 0.006 + c * 1.2)`
	deepSeekFlashUSDOffPeak = `tier("off_peak", p * 0.15 + cr * 0.003 + c * 0.6)`
	deepSeekProUSDPeak      = `tier("peak", p * 1.32 + cr * 0.044 + c * 3.96)`
	deepSeekProUSDOffPeak   = `tier("off_peak", p * 0.66 + cr * 0.022 + c * 1.98)`
	deepSeekFlashExpr       = deepSeekPeak + ` ? ` + deepSeekFlashUSDPeak + ` : ` + deepSeekFlashUSDOffPeak
)

// These native-CNY reference quotes are NOT customer billing defaults. They
// reconcile official wallet changes without applying the site's USD exchange
// rate. Source: https://api-docs.deepseek.com/zh-cn/quick_start/pricing/
// Verified 2026-12-03; historical prices before this snapshot are not assumed.
const (
	deepSeekFlashCNYPeak    = `tier("peak", p * 2 + cr * 0.04 + c * 8)`
	deepSeekFlashCNYOffPeak = `tier("off_peak", p * 1 + cr * 0.02 + c * 4)`
	deepSeekProCNYPeak      = `tier("peak", p * 9 + cr * 0.30 + c * 27)`
	deepSeekProCNYOffPeak   = `tier("off_peak", p * 4.5 + cr * 0.15 + c * 13.5)`
)

var deepSeekOfficialCNYMeteredExpr = map[string]string{
	constant.DeepSeekSearchModel: `tier("request", fixed(0.005))`,
	constant.DeepSeekFetchModel:  `tier("request", fixed(0.005))`,
	"deepseek-files":             `tier("page", fixed(0.0015)) * document_pages`,
	"deepseek-ocr":               `tier("page", fixed(0.0015)) * document_pages`,
	"deepseek-asr":               `tier("second", fixed(0.00010833333333333333)) * audio_seconds`,
	"deepseek-tts":               `tier("character", fixed(0.00015)) * speech_characters`,
}

// Built-in token prices use actual USD per million tokens. Keep new model
// defaults here instead of splitting them across the legacy ratio tables.
var builtinBillingExpr = map[string]string{
	// https://developers.openai.com/api/docs/pricing (Standard, 2026-09-09).
	// The Images API reports image output in output_tokens, normalized to c.
	"gpt-image-2":            `tier("standard", p * 5 + cr * 1.25 + img * 8 + img_cr * 2 + c * 30)`,
	"gpt-image-2.5-sunburst": `tier("standard", p * 5 + cr * 1.25 + img * 8 + img_cr * 2 + c * 30)`,
	"gpt-image-2.5-flare":    `tier("standard", p * 5 + cr * 1.25 + img * 8 + img_cr * 2 + c * 30)`,
	// https://developers.openai.com/api/docs/models/gpt-6-astra
	// https://developers.openai.com/api/docs/pricing (Standard, 2026-10-22):
	// cc is the 30m cache write and cc12h the 12h write. The long-context
	// rates apply to the whole request.
	// Do not infer service-tier discounts from incoming request parameters:
	// channels filter service_tier by default, so it may not reach the upstream.
	"gpt-6-astra": `len <= 272000 ? tier("standard", p * 10 + c * 50 + cr * 1 + cc * 12.5 + cc12h * 25) : tier("long_context", p * 20 + c * 75 + cr * 2 + cc * 25 + cc12h * 50)`,
	// https://developers.openai.com/api/docs/pricing (Standard, 2026-11-18).
	// GPT-6.2 uses the same context threshold and cache-write TTLs as above.
	"gpt-6.2-astra": `len <= 272000 ? tier("standard", p * 8 + c * 40 + cr * 0.4 + cc * 10 + cc12h * 20) : tier("long_context", p * 16 + c * 60 + cr * 0.8 + cc * 20 + cc12h * 40)`,
	"gpt-6.2-sol":   `len <= 272000 ? tier("standard", p * 2 + c * 10 + cr * 0.1 + cc * 2.5 + cc12h * 5) : tier("long_context", p * 4 + c * 15 + cr * 0.2 + cc * 5 + cc12h * 10)`,
	// https://api-docs.deepseek.com/quick_start/pricing (2026-10-17). Off-peak
	// is half the peak price. deepseek-v4-flash and deepseek-v4-flash-vision-exp
	// run on V4.1 Flash and bill at the Flash price. Images bill as input
	// tokens, and there is no cache-write price.
	"deepseek-flash":               deepSeekFlashExpr,
	"deepseek-v4-flash":            deepSeekFlashExpr,
	"deepseek-v4-flash-vision-exp": deepSeekFlashExpr,
	"deepseek-v4-pro":              deepSeekPeak + ` ? ` + deepSeekProUSDPeak + ` : ` + deepSeekProUSDOffPeak,
	// The Search and Fetch API routing names: $0.75 per 1,000 successful
	// requests each, the same pricing page. The calls carry no tokens.
	constant.DeepSeekSearchModel: `tier("request", fixed(0.00075))`,
	constant.DeepSeekFetchModel:  `tier("request", fixed(0.00075))`,
	// https://api-docs.deepseek.com/quick_start/pricing (2026-11-16).
	// Speech uses the published limited-time prices; quantities are not tokens.
	"deepseek-files": `tier("page", fixed(0.000225)) * document_pages`,
	"deepseek-ocr":   `tier("page", fixed(0.000225)) * document_pages`,
	"deepseek-asr":   `tier("second", fixed(0.00001611111111111111)) * audio_seconds`,
	"deepseek-tts":   `tier("character", fixed(0.0000225)) * speech_characters`,
}
