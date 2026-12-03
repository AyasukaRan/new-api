package billing_setting_test

import (
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/billing_setting"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGPT6AstraBuiltinBilling(t *testing.T) {
	settings := config.GlobalConfig.Get("billing_setting").(*billing_setting.BillingSetting)
	saved := *settings
	savedRatios, savedPrices := ratio_setting.ModelRatio2JSONString(), ratio_setting.ModelPrice2JSONString()
	savedOptions := common.OptionMap
	t.Cleanup(func() {
		*settings, common.OptionMap = saved, savedOptions
		require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(savedRatios))
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
	})
	common.OptionMap = map[string]string{"billing_setting.billing_mode": `{}`, "billing_setting.billing_expr": `{}`}
	require.NoError(t, config.GlobalConfig.LoadFromDB(common.OptionMap))
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{}`))
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{}`))
	assert.Equal(t, billing_setting.BillingModeTieredExpr, billing_setting.GetBillingMode("gpt-6-astra"))
	expression, ok := billing_setting.GetBillingExpr("gpt-6-astra")
	require.True(t, ok)

	for _, tc := range []struct {
		name                                       string
		input, output, cached, written, written12h int
		request                                    string
		quota                                      int
	}{
		{"standard", 1000, 100, 0, 0, 0, `{}`, 7500},
		{"client flex cannot discount standard pricing", 1000, 100, 0, 0, 0, `{"service_tier":"flex"}`, 7500},
		{"cache at context boundary", 272000, 1000, 200000, 20000, 0, `{}`, 510000},
		{"whole request above boundary", 272001, 1000, 200000, 20000, 0, `{}`, 1007510},
		// The prompt caching guide example: 4000 of the 7000 writes are 12h.
		{"12h cache writes", 12000, 0, 4000, 7000, 4000, `{}`, 75750},
		{"12h cache writes above boundary", 300000, 0, 200000, 20000, 10000, `{}`, 1375000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usage := &dto.Usage{
				PromptTokens: tc.input, CompletionTokens: tc.output,
				PromptTokensDetails: dto.InputTokenDetails{CachedTokens: tc.cached, CacheWriteTokens: tc.written,
					CacheWriteTokensDetails: &dto.CacheWriteTokenDetails{TTL30mTokens: tc.written - tc.written12h, TTL12hTokens: tc.written12h}},
			}
			params := service.BuildTieredTokenParams(usage, false, billingexpr.UsedVars(expression))
			result, err := billingexpr.ComputeTieredQuotaWithRequest(&billingexpr.BillingSnapshot{
				ExprString: expression, GroupRatio: 1, QuotaPerUnit: 500000,
			}, params, billingexpr.RequestInput{Body: []byte(tc.request)})
			require.NoError(t, err)
			assert.Equal(t, tc.quota, result.ActualQuotaAfterGroup)
		})
	}

	t.Run("admin options expose defaults without persisting them", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		ctx, _ := gin.CreateTestContext(recorder)
		controller.GetOptions(ctx)
		var response struct {
			Success bool
			Data    []model.Option
		}
		require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
		require.True(t, response.Success)
		found := map[string]string{}
		for _, option := range response.Data {
			if _, ok := common.OptionMap[option.Key]; ok {
				assert.NotContains(t, found, option.Key)
				var values map[string]string
				require.NoError(t, common.UnmarshalJsonStr(option.Value, &values))
				found[option.Key] = values["gpt-6-astra"]
				assert.Equal(t, `{}`, common.OptionMap[option.Key])
			}
		}
		assert.Equal(t, map[string]string{"billing_setting.billing_mode": "tiered_expr", "billing_setting.billing_expr": expression}, found)
	})

	for _, tc := range []struct {
		name, mode, expr, ratios, prices, wantMode string
	}{
		{"custom expression overrides legacy price", "tiered_expr", "p * 7", `{"gpt-6-astra":8}`, `{}`, "tiered_expr"},
		{"explicit ratio mode", "ratio", "", `{}`, `{}`, "ratio"},
		{"existing free token price", "", "", `{"gpt-6-astra":0}`, `{}`, "ratio"},
		{"existing per-call price", "", "", `{}`, `{"gpt-6-astra":0.1}`, "ratio"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			*settings = billing_setting.BillingSetting{BillingMode: map[string]string{}, BillingExpr: map[string]string{}}
			if tc.mode != "" {
				settings.BillingMode["gpt-6-astra"] = tc.mode
			}
			if tc.expr != "" {
				settings.BillingExpr["gpt-6-astra"] = tc.expr
			}
			require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(tc.ratios))
			require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(tc.prices))
			assert.Equal(t, tc.wantMode, billing_setting.GetBillingMode("gpt-6-astra"))
			actual, ok := billing_setting.GetBillingExpr("gpt-6-astra")
			assert.Equal(t, tc.expr, actual)
			assert.Equal(t, tc.expr != "", ok)
		})
	}
}

func TestGPT62BuiltinBilling(t *testing.T) {
	settings := config.GlobalConfig.Get("billing_setting").(*billing_setting.BillingSetting)
	saved := *settings
	savedRatios, savedPrices := ratio_setting.ModelRatio2JSONString(), ratio_setting.ModelPrice2JSONString()
	savedChannels := ratio_setting.ChannelModelPricing2JSONString()
	t.Cleanup(func() {
		*settings = saved
		require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(savedRatios))
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
		require.NoError(t, ratio_setting.UpdateChannelModelPricingByJSONString(savedChannels))
	})

	for modelIndex, name := range []string{"gpt-6.2-astra", "gpt-6.2-sol"} {
		t.Run(name, func(t *testing.T) {
			*settings = billing_setting.BillingSetting{BillingMode: map[string]string{}, BillingExpr: map[string]string{}, DeletedModels: map[string]bool{}}
			require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{}`))
			require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{}`))
			require.NoError(t, ratio_setting.UpdateChannelModelPricingByJSONString(`{}`))
			assert.Equal(t, billing_setting.BillingModeTieredExpr, billing_setting.GetBillingMode(name))
			expression, ok := billing_setting.GetBillingExpr(name)
			require.True(t, ok)

			for _, tc := range []struct {
				name                                       string
				input, output, cached, written, written12h int
				groupRatio                                 float64
				tier                                       string
				quotas                                     [2]int
			}{
				{"standard", 1000, 100, 0, 0, 0, 1, "standard", [2]int{6000, 1500}},
				{"group multiplier", 1000, 100, 0, 0, 0, 1.5, "standard", [2]int{9000, 2250}},
				{"cache read only", 1000, 0, 1000, 0, 0, 1, "standard", [2]int{200, 50}},
				{"30m cache write only", 1000, 0, 0, 1000, 0, 1, "standard", [2]int{5000, 1250}},
				{"12h cache write only", 1000, 0, 0, 1000, 1000, 1, "standard", [2]int{10000, 2500}},
				{"cache at context boundary", 272000, 1000, 200000, 20000, 0, 1, "standard", [2]int{368000, 92000}},
				{"whole request above boundary", 272001, 1000, 200000, 20000, 0, 1, "long_context", [2]int{726008, 181502}},
				{"mixed cache writes above boundary", 300000, 0, 200000, 20000, 10000, 1, "long_context", [2]int{1020000, 255000}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					usage := &dto.Usage{
						PromptTokens: tc.input, CompletionTokens: tc.output,
						PromptTokensDetails: dto.InputTokenDetails{CachedTokens: tc.cached, CacheWriteTokens: tc.written,
							CacheWriteTokensDetails: &dto.CacheWriteTokenDetails{TTL30mTokens: tc.written - tc.written12h, TTL12hTokens: tc.written12h}},
					}
					result, err := billingexpr.ComputeTieredQuota(&billingexpr.BillingSnapshot{
						ExprString: expression, GroupRatio: tc.groupRatio, QuotaPerUnit: 500000,
					}, service.BuildTieredTokenParams(usage, false, billingexpr.UsedVars(expression)))
					require.NoError(t, err)
					assert.Equal(t, tc.tier, result.MatchedTier)
					assert.Equal(t, tc.quotas[modelIndex], result.ActualQuotaAfterGroup)
				})
			}

			t.Run("new channels inherit and existing overrides win", func(t *testing.T) {
				require.NoError(t, ratio_setting.UpdateChannelModelPricingByJSONString(fmt.Sprintf(`{%q:{
					"8":{"billing_mode":"tiered_expr","billing_expr":"tier(\"custom\", p * 7)"},
					"12":{"billing_mode":"per_token","model_ratio":0},
					"13":{"billing_mode":"per_request","model_price":0}
				}}`, name)))
				for _, tc := range []struct {
					channel    int
					mode, expr string
				}{
					{8, "tiered_expr", `tier("custom", p * 7)`},
					{12, "per_token", ""},
					{13, "per_request", ""},
					{14, "tiered_expr", expression},
				} {
					assert.Equal(t, tc.mode, billing_setting.GetChannelBillingMode(name, tc.channel))
					actual, configured := billing_setting.GetChannelBillingExpr(name, tc.channel)
					assert.Equal(t, tc.expr, actual)
					assert.Equal(t, tc.expr != "", configured)
				}
			})

			t.Run("explicit global prices and removal override defaults", func(t *testing.T) {
				free := fmt.Sprintf(`{%q:0}`, name)
				for _, update := range []func(string) error{ratio_setting.UpdateModelRatioByJSONString, ratio_setting.UpdateModelPriceByJSONString} {
					require.NoError(t, update(free))
					assert.Equal(t, billing_setting.BillingModeRatio, billing_setting.GetBillingMode(name))
					_, configured := billing_setting.GetBillingExpr(name)
					assert.False(t, configured)
					require.NoError(t, update(`{}`))
				}
				settings.BillingMode[name] = billing_setting.BillingModeTieredExpr
				settings.BillingExpr[name] = `tier("custom", p * 3)`
				actual, configured := billing_setting.GetBillingExpr(name)
				require.True(t, configured)
				assert.Equal(t, settings.BillingExpr[name], actual)
				settings.DeletedModels[name] = true
				_, configured = billing_setting.GetBillingExpr(name)
				assert.False(t, configured)
			})
		})
	}
}

func TestImageModelBuiltinPricesAndOverrides(t *testing.T) {
	settings := config.GlobalConfig.Get("billing_setting").(*billing_setting.BillingSetting)
	saved := *settings
	savedRatios, savedPrices := ratio_setting.ModelRatio2JSONString(), ratio_setting.ModelPrice2JSONString()
	t.Cleanup(func() {
		*settings = saved
		require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(savedRatios))
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
	})
	for _, name := range []string{"gpt-image-2", "gpt-image-2.5-sunburst", "gpt-image-2.5-flare"} {
		t.Run(name, func(t *testing.T) {
			*settings = billing_setting.BillingSetting{BillingMode: map[string]string{}, BillingExpr: map[string]string{}}
			require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{}`))
			require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{}`))
			expression, ok := billing_setting.GetBillingExpr(name)
			require.True(t, ok)
			usage := &dto.Usage{PromptTokens: 1000, CompletionTokens: 100, PromptTokensDetails: dto.InputTokenDetails{
				CachedTokens: 300, ImageTokens: 600, CachedTokensDetails: &dto.CachedTokenDetails{ImageTokens: common.GetPointer(200)},
			}}
			result, err := billingexpr.ComputeTieredQuota(&billingexpr.BillingSnapshot{ExprString: expression, ExprHash: billingexpr.ExprHashString(expression), GroupRatio: 1, QuotaPerUnit: 500000},
				service.BuildTieredTokenParams(usage, false, billingexpr.UsedVars(expression)))
			require.NoError(t, err)
			assert.Equal(t, 4113, result.ActualQuotaAfterGroup)
			encoded, err := common.Marshal(map[string]float64{name: 0})
			require.NoError(t, err)
			require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(string(encoded)))
			assert.Equal(t, "ratio", billing_setting.GetBillingMode(name))
			require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{}`))
			require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(string(encoded)))
			assert.Equal(t, "ratio", billing_setting.GetBillingMode(name))
			settings.BillingMode[name] = "tiered_expr"
			settings.BillingExpr[name] = `tier("custom", p * 7)`
			actual, ok := billing_setting.GetBillingExpr(name)
			require.True(t, ok)
			assert.Equal(t, settings.BillingExpr[name], actual)
		})
	}
}

// DeepSeek prices are peak/off-peak expressions in USD per 1M tokens; peak is
// twice off-peak. The same usage settles to the same quota from a Chat,
// Responses or Anthropic response, and the Search/Fetch routing names cost
// $0.75 per 1,000 requests with no token price. Which tier runs depends on the clock; both are pinned here.
func TestDeepSeekBuiltinBilling(t *testing.T) {
	settings := config.GlobalConfig.Get("billing_setting").(*billing_setting.BillingSetting)
	saved := *settings
	savedRatios, savedPrices := ratio_setting.ModelRatio2JSONString(), ratio_setting.ModelPrice2JSONString()
	t.Cleanup(func() {
		*settings = saved
		require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(savedRatios))
		require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(savedPrices))
	})
	*settings = billing_setting.BillingSetting{BillingMode: map[string]string{}, BillingExpr: map[string]string{}}
	require.NoError(t, ratio_setting.UpdateModelRatioByJSONString(`{}`))
	require.NoError(t, ratio_setting.UpdateModelPriceByJSONString(`{}`))

	// 1000 cache-miss + 2000 cache-hit input tokens and 500 output tokens.
	chat := &dto.Usage{PromptTokens: 3000, CompletionTokens: 500, PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 2000}}
	responses := &dto.Usage{}
	service.ApplyResponsesUsage(responses, &dto.Usage{InputTokens: 3000, OutputTokens: 500, InputTokensDetails: &dto.InputTokenDetails{CachedTokens: 2000}})
	anthropic := &dto.Usage{PromptTokens: 1000, CompletionTokens: 500, PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 2000}, UsageSemantic: "anthropic"}
	quota := func(expression string, usage *dto.Usage) billingexpr.TieredResult {
		params := service.BuildTieredTokenParams(usage, usage.UsageSemantic == "anthropic", billingexpr.UsedVars(expression))
		result, err := billingexpr.ComputeTieredQuota(&billingexpr.BillingSnapshot{
			ExprString: expression, ExprHash: billingexpr.ExprHashString(expression), GroupRatio: 1, QuotaPerUnit: 500000,
		}, params)
		require.NoError(t, err)
		return result
	}
	for model, want := range map[string]map[string]int{
		// flash: 1000*0.15 + 2000*0.003 + 500*0.6 = $0.000456 off-peak.
		"deepseek-flash":               {"off_peak": 228, "peak": 456},
		"deepseek-v4-flash":            {"off_peak": 228, "peak": 456},
		"deepseek-v4-flash-vision-exp": {"off_peak": 228, "peak": 456},
		// pro: 1000*0.66 + 2000*0.022 + 500*1.98 = $0.001694 off-peak.
		"deepseek-v4-pro": {"off_peak": 847, "peak": 1694},
	} {
		t.Run(model, func(t *testing.T) {
			assert.Equal(t, billing_setting.BillingModeTieredExpr, billing_setting.GetBillingMode(model))
			expression, ok := billing_setting.GetBillingExpr(model)
			require.True(t, ok)
			for name, usage := range map[string]*dto.Usage{"chat": chat, "responses": responses, "anthropic": anthropic} {
				result := quota(expression, usage)
				require.Contains(t, want, result.MatchedTier, name)
				assert.Equal(t, want[result.MatchedTier], result.ActualQuotaAfterGroup, name)
			}
		})
	}
	for _, model := range []string{"deepseek-search", "deepseek-fetch"} {
		expression, ok := billing_setting.GetBillingExpr(model)
		require.True(t, ok, model)
		result := quota(expression, &dto.Usage{})
		assert.Equal(t, billingexpr.BillingUnitRequest, result.BillingUnit, model)
		assert.Equal(t, 375, result.ActualQuotaAfterGroup, model)
	}
}

func TestDeepSeekOfficialQuotePrices(t *testing.T) {
	for _, tc := range []struct {
		model, currency string
		peak, offPeak   float64
	}{
		{"deepseek-flash", "CNY", 0.00608, 0.00304},
		{"deepseek-v4-flash", "CNY", 0.00608, 0.00304},
		{"deepseek-v4-flash-vision-exp", "CNY", 0.00608, 0.00304},
		{"deepseek-v4-pro", "CNY", 0.0231, 0.01155},
		{"deepseek-flash", "USD", 0.000912, 0.000456},
		{"deepseek-v4-flash", "USD", 0.000912, 0.000456},
		{"deepseek-v4-flash-vision-exp", "USD", 0.000912, 0.000456},
		{"deepseek-v4-pro", "USD", 0.003388, 0.001694},
	} {
		t.Run(tc.model+"/"+tc.currency, func(t *testing.T) {
			for _, moment := range []struct {
				at, tier string
				amount   float64
			}{
				{"2026-12-03T09:00:00+08:00", "peak", tc.peak},
				{"2026-12-03T12:00:00+08:00", "off_peak", tc.offPeak},
			} {
				at, err := time.Parse(time.RFC3339, moment.at)
				require.NoError(t, err)
				quote, ok := billing_setting.GetDeepSeekOfficialQuote(tc.model, tc.currency, at)
				require.True(t, ok)
				assert.Equal(t, tc.currency, quote.Currency)
				assert.NotEmpty(t, quote.Version)
				assert.False(t, at.Before(quote.EffectiveFrom))
				assert.True(t, at.Before(quote.EffectiveUntil))
				raw, trace, err := billingexpr.RunExpr(quote.Expression, billingexpr.TokenParams{P: 1000, CR: 2000, C: 500})
				require.NoError(t, err)
				assert.InDelta(t, moment.amount, raw/1_000_000, 1e-12)
				assert.Equal(t, moment.tier, trace.MatchedTier)
				assert.Equal(t, moment.tier, quote.Tier)
			}
		})
	}

	for _, tc := range []struct {
		model    string
		usage    *billingexpr.MeteredUsage
		cny, usd float64
	}{
		{"deepseek-search", nil, 0.005, 0.00075},
		{"deepseek-fetch", nil, 0.005, 0.00075},
		{"deepseek-files", &billingexpr.MeteredUsage{Unit: billingexpr.BillingUnitPage, Count: 2}, 0.003, 0.00045},
		{"deepseek-ocr", &billingexpr.MeteredUsage{Unit: billingexpr.BillingUnitPage, Count: 2}, 0.003, 0.00045},
		{"deepseek-asr", &billingexpr.MeteredUsage{Unit: billingexpr.BillingUnitSecond, Count: 36}, 0.0039, 0.00058},
		{"deepseek-tts", &billingexpr.MeteredUsage{Unit: billingexpr.BillingUnitCharacter, Count: 4}, 0.0006, 0.00009},
	} {
		for currency, amount := range map[string]float64{"CNY": tc.cny, "USD": tc.usd} {
			t.Run(tc.model+"/"+currency, func(t *testing.T) {
				quote, ok := billing_setting.GetDeepSeekOfficialQuote(tc.model, currency, time.Date(2026, 12, 3, 2, 0, 0, 0, time.UTC))
				require.True(t, ok)
				raw, trace, err := billingexpr.RunExprWithRequest(quote.Expression, billingexpr.TokenParams{P: 999, C: 999}, billingexpr.RequestInput{MeteredUsage: tc.usage})
				require.NoError(t, err)
				assert.InDelta(t, amount, raw/1_000_000, 1e-12)
				assert.Equal(t, quote.Tier, trace.MatchedTier)
			})
		}
	}
}

func TestDeepSeekOfficialQuoteCalendar(t *testing.T) {
	for _, tc := range []struct {
		at, tier string
	}{
		{"2026-11-19T00:00:00+08:00", "off_peak"},
		{"2026-12-02T10:00:00+08:00", "peak"},
		{"2026-12-02T23:59:59+08:00", "off_peak"},
		{"2026-12-03T08:59:59+08:00", "off_peak"},
		{"2026-12-03T09:00:00+08:00", "peak"},
		{"2026-12-03T11:59:59+08:00", "peak"},
		{"2026-12-03T12:00:00+08:00", "off_peak"},
		{"2026-12-03T13:59:59+08:00", "off_peak"},
		{"2026-12-03T14:00:00+08:00", "peak"},
		{"2026-12-03T17:59:59+08:00", "peak"},
		{"2026-12-03T18:00:00+08:00", "off_peak"},
		{"2026-12-03T01:00:00Z", "peak"},
		{"2026-12-05T10:00:00+08:00", "off_peak"},
		{"2026-12-25T10:00:00+08:00", "peak"},
		{"2027-01-01T10:00:00+08:00", "off_peak"},
		{"2027-02-08T10:00:00+08:00", "off_peak"},
		{"2027-02-14T10:00:00+08:00", "off_peak"}, // Makeup Sunday remains off-peak.
		{"2027-02-15T10:00:00+08:00", "peak"},
		{"2027-04-05T10:00:00+08:00", "off_peak"},
		{"2027-05-05T10:00:00+08:00", "off_peak"},
		{"2027-05-08T10:00:00+08:00", "off_peak"}, // Makeup Saturday remains off-peak.
		{"2027-06-09T10:00:00+08:00", "off_peak"},
		{"2027-09-15T10:00:00+08:00", "off_peak"},
		{"2027-10-07T10:00:00+08:00", "off_peak"},
		{"2027-10-08T10:00:00+08:00", "peak"},
	} {
		t.Run(tc.at, func(t *testing.T) {
			at, err := time.Parse(time.RFC3339, tc.at)
			require.NoError(t, err)
			quote, ok := billing_setting.GetDeepSeekOfficialQuote("deepseek-flash", "CNY", at)
			require.True(t, ok)
			_, trace, err := billingexpr.RunExpr(quote.Expression, billingexpr.TokenParams{P: 1000})
			require.NoError(t, err)
			assert.Equal(t, tc.tier, trace.MatchedTier)
		})
	}

	for _, tc := range []struct {
		model, currency, at string
	}{
		{"deepseek-flash", "CNY", "2026-11-18T23:59:59+08:00"},
		{"deepseek-flash", "CNY", "2028-01-01T00:00:00+08:00"},
		{"deepseek-flash", "RMB", "2026-12-03T09:00:00+08:00"},
		{"deepseek-chat", "CNY", "2026-12-03T09:00:00+08:00"},
		{"web_search", "CNY", "2026-12-03T09:00:00+08:00"},
		{"gpt-6.2-sol", "USD", "2026-12-03T09:00:00+08:00"},
	} {
		at, err := time.Parse(time.RFC3339, tc.at)
		require.NoError(t, err)
		quote, ok := billing_setting.GetDeepSeekOfficialQuote(tc.model, tc.currency, at)
		assert.False(t, ok, "%+v", tc)
		assert.Empty(t, quote)
	}
}
