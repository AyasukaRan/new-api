package service

import (
	"fmt"
	"math"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/pkg/keyusage"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	hosttypes "github.com/QuantumNous/new-api/types"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/mysql"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func TestDeepSeekOfficialLogCost(t *testing.T) {
	peak := time.Date(2026, time.December, 3, 10, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	for _, tc := range []struct {
		name      string
		patch     map[string]any
		prompt    int
		plain     bool
		kind      int
		model     string
		wantError bool
	}{
		{name: "actual streaming usage"},
		{name: "document image input is already included in prompt", patch: map[string]any{"request_path": "/v1/chat/completions", "image": true, "image_output": 600}},
		{name: "typed actual HTTP usage", plain: true, patch: map[string]any{"admin_info": map[string]any{"usage_billing_path": usageBillingPathOpenAI}}},
		{name: "customer quota and fixed price do not change official cost", patch: map[string]any{"billing_unit": "request", "model_price": 999, "group_ratio": 999, "billing_tokens": map[string]any{"p": 999999}}},
		{name: "verified HTTP usage", plain: true, patch: map[string]any{"admin_info": map[string]any{"usage_billing_path": usageBillingPathUpstream, "upstream_usage_verified": true, "cost": map[string]any{"base_quota": 0, "cost_quota": 0}}}},
		{name: "channel tests spend upstream funds", kind: model.LogTypeTestConsume},
		{name: "mapped model", model: "custom-flash", patch: map[string]any{"is_model_mapped": true, "upstream_model_name": "deepseek-flash"}},
		{name: "response observation records routed model", model: "deepseek-flash-max", patch: map[string]any{"response_model": map[string]any{"upstream_model": "deepseek-flash"}}},
		{name: "Anthropic independent cache counts", prompt: 1000, patch: map[string]any{"usage_semantic": "anthropic", "admin_info": map[string]any{"usage_billing_path": usageBillingPathAnthropic}}},
		{name: "native search and fetch are free", patch: map[string]any{"tool_surcharges": []ToolSurchargeItem{{Name: "deepseek_search", Count: 5, Price: 20}, {Name: "deepseek_fetch", Count: 2, Price: 10}}}},
		{name: "historical HTTP provenance missing", plain: true, wantError: true},
		{name: "local estimate", patch: map[string]any{"admin_info": map[string]any{"usage_billing_path": usageBillingPathUpstream, "local_count_tokens": true}}, wantError: true},
		{name: "typed estimate", patch: map[string]any{"admin_info": map[string]any{"usage_billing_path": usageBillingPathOpenAIEstimated}}, wantError: true},
		{name: "cache count missing", patch: map[string]any{"cache_tokens": nil}, wantError: true},
		{name: "cache exceeds input", patch: map[string]any{"cache_tokens": 3001}, wantError: true},
		{name: "fractional count", patch: map[string]any{"cache_tokens": 1.5}, wantError: true},
		{name: "negative count", prompt: -1, wantError: true},
		{name: "input total conflicts", patch: map[string]any{"input_tokens_total": 999}, wantError: true},
		{name: "stream incomplete", patch: map[string]any{"stream_status": map[string]any{"status": "error"}}, wantError: true},
		{name: "unknown model mapping", patch: map[string]any{"is_model_mapped": true}, wantError: true},
		{name: "conflicting model observations", patch: map[string]any{"upstream_model_name": "deepseek-flash", "response_model": map[string]any{"upstream_model": "deepseek-v4-pro"}}, wantError: true},
		{name: "cache write unsupported", patch: map[string]any{"cache_creation_tokens": 4}, wantError: true},
		{name: "separate file metering unsupported", patch: map[string]any{"metered_usage": map[string]any{"unit": "page", "count": 3}}, wantError: true},
		{name: "unknown tool fee", patch: map[string]any{"tool_surcharges": []ToolSurchargeItem{{Name: "unknown_billable_tool", Count: 1, Price: 1}}}, wantError: true},
		{name: "error log zero columns do not prove free", kind: model.LogTypeError, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := map[string]any{"cache_tokens": 2000, "stream_status": map[string]any{"status": "ok"}, "admin_info": map[string]any{"usage_billing_path": usageBillingPathUpstream}}
			for key, value := range tc.patch {
				other[key] = value
			}
			encoded, err := common.Marshal(other)
			require.NoError(t, err)
			log := &model.Log{Type: model.LogTypeConsume, CreatedAt: peak.Unix(), ModelName: "deepseek-flash", PromptTokens: 3000, CompletionTokens: 500, IsStream: !tc.plain, Other: string(encoded), Quota: 12345}
			if tc.prompt != 0 {
				log.PromptTokens = tc.prompt
			}
			if tc.kind != 0 {
				log.Type = tc.kind
				if tc.kind == model.LogTypeError {
					log.PromptTokens, log.CompletionTokens = 0, 0
				}
			}
			if tc.model != "" {
				log.ModelName = tc.model
			}
			before := *log
			cost, quote, err := DeepSeekOfficialLogCost(log, "CNY")
			assert.Equal(t, before, *log, "reference pricing must not mutate persisted accounting")
			if tc.wantError {
				require.Error(t, err)
				assert.True(t, cost.IsZero())
				if tc.name == "historical HTTP provenance missing" {
					cost, _, err = DeepSeekHistoricalOfficialLogCost(log, "CNY")
					require.NoError(t, err)
					assert.True(t, decimal.RequireFromString("0.00608").Equal(cost))
					assert.Equal(t, before, *log, "historical estimation cannot rewrite the stored charge or proof")
				}
				if tc.name == "error log zero columns do not prove free" {
					_, _, err = DeepSeekHistoricalOfficialLogCost(log, "CNY")
					require.Error(t, err, "provisional mode must still report an unconfirmed zero-token failure")
				}
				return
			}
			require.NoError(t, err)
			assert.True(t, decimal.RequireFromString("0.00608").Equal(cost), cost.String())
			assert.Equal(t, "peak", quote.Tier)
			assert.Equal(t, "CNY", quote.Currency)
			log.CreatedAt = peak.Add(3 * time.Hour).Unix()
			cost, quote, err = DeepSeekOfficialLogCost(log, "CNY")
			require.NoError(t, err)
			assert.True(t, decimal.RequireFromString("0.00304").Equal(cost), cost.String())
			assert.Equal(t, "off_peak", quote.Tier)
			log.CreatedAt = time.Date(2026, time.November, 18, 10, 0, 0, 0, peak.Location()).Unix()
			_, _, err = DeepSeekOfficialLogCost(log, "CNY")
			assert.Error(t, err, "a price before the verified catalog window stays unknown")
		})
	}
	for _, status := range []int{422, 429, 503, 200, 0} {
		t.Run(fmt.Sprintf("original upstream status %d", status), func(t *testing.T) {
			metadata, err := common.Marshal(map[string]any{
				"request_path": "/v1/chat/completions", "status_code": 422,
				"admin_info": map[string]any{"deepseek_upstream_http_status": status},
			})
			require.NoError(t, err)
			log := &model.Log{Type: model.LogTypeError, CreatedAt: peak.Unix(), ModelName: "deepseek-flash", Other: string(metadata)}
			cost, quote, err := DeepSeekOfficialLogCost(log, "CNY")
			if status == 422 || status == 429 {
				require.NoError(t, err)
				assert.True(t, cost.IsZero())
				assert.Equal(t, "rejected", quote.Tier)
			} else {
				require.Error(t, err, "a mapped client status or failed 200 stream cannot prove a free rejection")
			}
		})
	}
}

func TestDeepSeekOfficialDirectToolLogCost(t *testing.T) {
	for _, tc := range []struct {
		name      string
		path      string
		model     string
		kind      int
		stream    bool
		prompt    int
		patch     map[string]any
		wantError bool
	}{
		{name: "direct search", path: "/v1/tools/search", model: constant.DeepSeekSearchModel},
		{name: "direct fetch", path: "/v1/tools/fetch", model: constant.DeepSeekFetchModel},
		{name: "test search also spends upstream funds", path: "/v1/tools/search", model: constant.DeepSeekSearchModel, kind: model.LogTypeTestConsume},
		{name: "name alone is not success evidence", model: constant.DeepSeekSearchModel, wantError: true},
		{name: "chat model alias is not a direct call", path: "/v1/chat/completions", model: constant.DeepSeekSearchModel, wantError: true},
		{name: "alpha search has different success semantics", path: "/v1/alpha/search", model: constant.DeepSeekSearchModel, wantError: true},
		{name: "endpoint and model disagree", path: "/v1/tools/search", model: constant.DeepSeekFetchModel, wantError: true},
		{name: "unknown model", path: "/v1/tools/search", model: "unknown-search", wantError: true},
		{name: "failed call", path: "/v1/tools/search", model: constant.DeepSeekSearchModel, kind: model.LogTypeError, wantError: true},
		{name: "stream is not a direct call", path: "/v1/tools/search", model: constant.DeepSeekSearchModel, stream: true, patch: map[string]any{"stream_status": map[string]any{"status": "ok"}}, wantError: true},
		{name: "token metering conflicts", path: "/v1/tools/search", model: constant.DeepSeekSearchModel, prompt: 1, wantError: true},
		{name: "cache quantity missing", path: "/v1/tools/search", model: constant.DeepSeekSearchModel, patch: map[string]any{"cache_tokens": nil}, wantError: true},
		{name: "upstream provenance missing", path: "/v1/tools/search", model: constant.DeepSeekSearchModel, patch: map[string]any{"admin_info": map[string]any{}}, wantError: true},
		{name: "unconfirmed historical call", path: "/v1/tools/search", model: constant.DeepSeekSearchModel, patch: map[string]any{"admin_info": map[string]any{"usage_billing_path": usageBillingPathUpstream, "cost_unconfirmed": true}}, wantError: true},
		{name: "nonbillable HTTP status", path: "/v1/tools/search", model: constant.DeepSeekSearchModel, patch: map[string]any{"admin_info": map[string]any{"usage_billing_path": usageBillingPathUpstream, "deepseek_upstream_http_status": 202}}, wantError: true},
		{name: "failed completion", path: "/v1/tools/search", model: constant.DeepSeekSearchModel, patch: map[string]any{"stream_status": map[string]any{"status": "ok", "response_status": "failed"}}, wantError: true},
		{name: "model mapping is not direct tool evidence", path: "/v1/tools/search", model: constant.DeepSeekSearchModel, patch: map[string]any{"is_model_mapped": true, "upstream_model_name": "deepseek-flash"}, wantError: true},
		{name: "other metering stays unknown", path: "/v1/tools/search", model: constant.DeepSeekSearchModel, patch: map[string]any{"metered_usage": map[string]any{"unit": "page", "count": 1}}, wantError: true},
		{name: "nested tool charge is not a direct call", path: "/v1/tools/search", model: constant.DeepSeekSearchModel, patch: map[string]any{"tool_surcharges": []ToolSurchargeItem{{Name: "deepseek_search", Count: 1}}}, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := map[string]any{
				"request_path": tc.path, "cache_tokens": 0, "billing_unit": "request", "group_ratio": 0.3,
				"admin_info": map[string]any{"usage_billing_path": usageBillingPathUpstream, "cost": map[string]int{"cost_quota": 0}},
			}
			for key, value := range tc.patch {
				other[key] = value
			}
			metadata, err := common.Marshal(other)
			require.NoError(t, err)
			log := &model.Log{Type: model.LogTypeConsume, CreatedAt: time.Date(2026, time.December, 2, 3, 0, 0, 0, time.UTC).Unix(), ModelName: tc.model, IsStream: tc.stream, PromptTokens: tc.prompt, Other: string(metadata)}
			if tc.kind != 0 {
				log.Type = tc.kind
			}
			before := *log
			for _, historical := range []bool{false, true} {
				costLog := DeepSeekOfficialLogCost
				if historical {
					costLog = DeepSeekHistoricalOfficialLogCost
				}
				for _, price := range []struct{ currency, amount string }{{"CNY", "0.005"}, {"USD", "0.00075"}} {
					cost, quote, err := costLog(log, price.currency)
					assert.Equal(t, before, *log, "reference pricing cannot rewrite the user charge or stored zero cost")
					if tc.wantError {
						require.Error(t, err)
						assert.True(t, cost.IsZero())
						continue
					}
					require.NoError(t, err)
					assert.True(t, decimal.RequireFromString(price.amount).Equal(cost), cost.String())
					assert.Equal(t, price.currency, quote.Currency)
					assert.Equal(t, "request", quote.Tier)
				}
			}
		})
	}
}

func TestDeepSeekUpstreamUsageEvidence(t *testing.T) {
	for _, tc := range []struct {
		usage    string
		verified bool
	}{
		{`{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"prompt_cache_hit_tokens":80,"prompt_cache_miss_tokens":20}`, true},
		{`{"prompt_tokens":100,"completion_tokens":20,"prompt_tokens_details":{"cached_tokens":80}}`, true},
		{`{"prompt_tokens":0,"completion_tokens":0,"prompt_cache_hit_tokens":0}`, true},
		{`{"prompt_tokens":100,"completion_tokens":20}`, false},
		{`{"prompt_tokens":100,"completion_tokens":20,"prompt_cache_hit_tokens":101}`, false},
		{`{"prompt_tokens":100,"completion_tokens":20,"prompt_cache_hit_tokens":80,"prompt_cache_miss_tokens":30}`, false},
		{`{"prompt_tokens":100,"completion_tokens":20,"prompt_cache_hit_tokens":80,"prompt_tokens_details":{"cached_tokens":0}}`, false},
		{`{"prompt_tokens":100,"completion_tokens":20,"prompt_cache_hit_tokens":80,"total_tokens":100}`, false},
		{`{"prompt_tokens":-1,"completion_tokens":20,"prompt_cache_hit_tokens":0}`, false},
		{`{"prompt_tokens":100.5,"completion_tokens":20,"prompt_cache_hit_tokens":0}`, false},
		{`{"prompt_tokens":2147483647,"completion_tokens":1,"prompt_cache_hit_tokens":0}`, false},
		{`null`, false},
	} {
		assert.Equal(t, tc.verified, DeepSeekUpstreamTokenUsageVerified([]byte(`{"usage":`+tc.usage+`}`)), tc.usage)
	}
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	ctx.Set("upstream_usage_verified", true)
	ctx.Set("deepseek_upstream_http_status", 429)
	info := &relaycommon.RelayInfo{IsChannelTest: true, ChannelMeta: &relaycommon.ChannelMeta{ChannelType: constant.ChannelTypeDeepSeek, ChannelId: 2, ApiKey: "fixture-upstream-key"}}
	other := model.NewLogOther()
	AppendRelayLogAdminInfo(ctx, info, other)
	admin, ok := other.Snapshot()["admin_info"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, (&model.Channel{Id: 2}).KeyIdentity("fixture-upstream-key"), admin["official_usage_key_identity"])
	assert.Equal(t, true, admin["upstream_usage_verified"])
	assert.Equal(t, 429, admin["deepseek_upstream_http_status"])
	assert.NotContains(t, other.JSONString(), "fixture-upstream-key")
	info.ChannelType = constant.ChannelTypeOpenAI
	other = model.NewLogOther()
	AppendRelayLogAdminInfo(ctx, info, other)
	admin, ok = other.Snapshot()["admin_info"].(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, admin, "official_usage_key_identity")
	assert.NotContains(t, admin, "upstream_usage_verified")
}

func TestKeyRoutingEstimateDoesNotChangeBilling(t *testing.T) {
	oldCount := constant.CountToken
	constant.CountToken = false
	t.Cleanup(func() { constant.CountToken = oldCount })
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	common.SetContextKey(ctx, constant.ContextKeyOriginalModel, "gpt-4o")
	common.SetContextKey(ctx, constant.ContextKeyPromptTokens, 777)
	var request dto.GeneralOpenAIRequest
	require.NoError(t, common.UnmarshalJsonStr(`{"model":"gpt-4o","messages":[{"role":"system","content":"Keep the answer concise."},{"role":"user","content":"Explain the moon."}],"max_completion_tokens":64}`, &request))
	expression := `tier("base", p * 2 + c * 4)`
	snapshot := &billingexpr.BillingSnapshot{ExprString: expression, ExprHash: billingexpr.ExprHashString(expression), GroupRatio: 9, EstimatedQuotaAfterGroup: 456}
	info := &relaycommon.RelayInfo{RelayFormat: types.RelayFormatOpenAI, TieredBillingSnapshot: snapshot, FinalPreConsumedQuota: 123}
	info.SetEstimatePromptTokens(333)
	estimate, err := EstimateKeyRoutingUsage(ctx, info, &request)
	require.NoError(t, err)
	assert.Positive(t, estimate.InputTokens)
	assert.EqualValues(t, 64, estimate.OutputTokens)
	require.NotNil(t, estimate.BaseCostUSD)
	assert.InDelta(t, (float64(estimate.InputTokens)*2+64*4)/1_000_000, *estimate.BaseCostUSD, 1e-12)
	assert.Equal(t, 777, common.GetContextKeyInt(ctx, constant.ContextKeyPromptTokens))
	assert.Equal(t, 333, info.GetEstimatePromptTokens())
	assert.Equal(t, 123, info.FinalPreConsumedQuota)
	assert.Equal(t, 456, snapshot.EstimatedQuotaAfterGroup)
	assert.Nil(t, estimate.CostUSD(nil))
	assert.Nil(t, (KeyRoutingEstimate{BaseCostUSD: common.GetPointer(float64(keyusage.MaxCostUSD + 1))}).CostUSD(common.GetPointer(1.0)), "over-limit costs must remain unknown without dropping token estimates")
	zeroCost := estimate.CostUSD(common.GetPointer(0.0))
	require.NotNil(t, zeroCost)
	assert.Zero(t, *zeroCost)
	assert.InDelta(t, *estimate.BaseCostUSD*0.5, *estimate.CostUSD(common.GetPointer(0.5)), 1e-12)

	// Retrying reuses the token estimate while recomputing the new channel's
	// price. This request mutation stands in for an already consumed media body.
	request.Messages = nil
	info.TieredBillingSnapshot = &billingexpr.BillingSnapshot{ExprString: `tier("request", fixed(0.25))`, ExprHash: billingexpr.ExprHashString(`tier("request", fixed(0.25))`)}
	retry, err := EstimateKeyRoutingUsage(ctx, info, &request)
	require.NoError(t, err)
	assert.Equal(t, estimate.InputTokens, retry.InputTokens)
	require.NotNil(t, retry.BaseCostUSD)
	assert.Equal(t, 0.25, *retry.BaseCostUSD)

	info.TieredBillingSnapshot = nil
	unknown, err := EstimateKeyRoutingUsage(ctx, info, &request)
	require.NoError(t, err)
	assert.Nil(t, unknown.BaseCostUSD, "an uninitialized price is unknown, not free")
	zeroLimit := request
	zeroLimit.MaxCompletionTokens = common.GetPointer(uint(0))
	zeroOutput, err := EstimateKeyRoutingUsage(ctx, info, &zeroLimit)
	require.NoError(t, err)
	assert.Zero(t, zeroOutput.OutputTokens)
}

func TestKeyRoutingUsagePreservesPhysicalTokens(t *testing.T) {
	for _, tc := range []struct {
		name          string
		usage         *dto.Usage
		input, output int64
	}{
		{"OpenAI cache and image subsets", &dto.Usage{PromptTokens: 1000, CompletionTokens: 20, PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 800, ImageTokens: 300, CachedCreationTokens: 100}}, 1000, 20},
		{"Anthropic independent cache counts", &dto.Usage{PromptTokens: 9999, BillingUsage: dto.NewClaudeMessagesBillingUsage(&dto.ClaudeUsage{InputTokens: 100, OutputTokens: 20, CacheReadInputTokens: 300, CacheCreationInputTokens: 50, CacheCreation: &dto.ClaudeCacheCreationUsage{Ephemeral5mInputTokens: 10, Ephemeral1hInputTokens: 20}})}, 450, 20},
		{"Anthropic split-only writes", &dto.Usage{UsageSemantic: dto.BillingUsageSemanticAnthropic, PromptTokens: 100, CompletionTokens: 20, ClaudeCacheCreation5mTokens: 10, ClaudeCacheCreation1hTokens: 20}, 130, 20},
		{"Responses input output aliases", &dto.Usage{InputTokens: 40, OutputTokens: 5}, 40, 5},
		{"Explicit zero usage", &dto.Usage{}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			info := &relaycommon.RelayInfo{KeyUsageReservation: &keyusage.Reservation{ID: "fixture"}, UpstreamCostRatio: common.GetPointer(0.5), FinalPreConsumedQuota: 777}
			base := 100.0
			observeKeyRoutingUsage(ctx, info, tc.usage, &base)
			require.NotNil(t, info.KeyUsageObservation)
			assert.Equal(t, tc.input, info.KeyUsageObservation.InputTokens)
			assert.Equal(t, tc.output, info.KeyUsageObservation.OutputTokens)
			require.NotNil(t, info.KeyUsageObservation.CostUSD)
			assert.InDelta(t, 50/common.QuotaPerUnit, *info.KeyUsageObservation.CostUSD, 1e-12)
			assert.False(t, info.KeyUsageObservation.CostActual)
			assert.False(t, info.KeyUsageObservation.TokensEstimated)
			assert.Equal(t, 777, info.FinalPreConsumedQuota)
			MarkKeyRoutingTokensEstimated(ctx)
			observeKeyRoutingUsage(ctx, info, tc.usage, nil)
			assert.Equal(t, tc.input*2, info.KeyUsageObservation.InputTokens)
			assert.Equal(t, tc.output*2, info.KeyUsageObservation.OutputTokens)
			assert.True(t, info.KeyUsageObservation.TokensEstimated)
			assert.Nil(t, info.KeyUsageObservation.CostUSD, "one unpriced event makes the attempt total unknown")
		})
	}
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	info := &relaycommon.RelayInfo{KeyUsageReservation: &keyusage.Reservation{ID: "fixture"}, UpstreamCostRatio: common.GetPointer(0.0)}
	observeKeyRoutingUsage(ctx, info, nil, common.GetPointer(100.0))
	assert.Nil(t, info.KeyUsageObservation, "missing upstream usage must not become measured zero usage")
	observeKeyRoutingUsage(ctx, info, &dto.Usage{PromptTokens: 10}, common.GetPointer(100.0))
	require.NotNil(t, info.KeyUsageObservation.CostUSD)
	assert.Zero(t, *info.KeyUsageObservation.CostUSD)

	info.KeyUsageObservation = nil
	info.UpstreamCostRatio = common.GetPointer(1.0)
	previousQuotaPerUnit := common.QuotaPerUnit
	common.QuotaPerUnit = 1
	t.Cleanup(func() { common.QuotaPerUnit = previousQuotaPerUnit })
	base := float64(keyusage.MaxCostUSD) * common.QuotaPerUnit * 0.75
	observeKeyRoutingUsage(ctx, info, &dto.Usage{PromptTokens: 10}, &base)
	require.NotNil(t, info.KeyUsageObservation.CostUSD)
	observeKeyRoutingUsage(ctx, info, &dto.Usage{PromptTokens: 20}, &base)
	assert.EqualValues(t, 30, info.KeyUsageObservation.InputTokens)
	assert.Nil(t, info.KeyUsageObservation.CostUSD, "an accumulated out-of-range cost cannot discard measured tokens")

	common.SetContextKey(ctx, constant.ContextKeyLocalCountTokens, true)
	MarkKeyRoutingTokensEstimated(ctx)
	_, apiErr := PrepareChannelKeyUsage(ctx, info, nil, false)
	require.Nil(t, apiErr)
	info.KeyUsageReservation = &keyusage.Reservation{ID: "next-attempt"}
	observeKeyRoutingUsage(ctx, info, &dto.Usage{PromptTokens: 40}, nil)
	assert.False(t, info.KeyUsageObservation.TokensEstimated, "a previous attempt's billing flag must not relabel new upstream usage")
	assert.True(t, common.GetContextKeyBool(ctx, constant.ContextKeyLocalCountTokens), "routing must not alter the billing flag")
	MarkKeyRoutingTokensEstimated(ctx)
	observeKeyRoutingUsage(ctx, info, &dto.Usage{PromptTokens: 5}, nil)
	assert.True(t, info.KeyUsageObservation.TokensEstimated)
}

// The configured DSNs must point at isolated test databases. Each dialect runs
// the real reservation, settlement and log paths with the same billing cases.
func TestFixedPriceBillingDatabaseMatrix(t *testing.T) {
	for _, dialect := range []struct {
		name   common.DatabaseType
		env    string
		logEnv string
	}{
		{common.DatabaseTypeSQLite, "", ""},
		{common.DatabaseTypeMySQL, "TEST_FIXED_MYSQL_DSN", "TEST_FIXED_MYSQL_LOG_DSN"},
		{common.DatabaseTypePostgreSQL, "TEST_FIXED_POSTGRES_DSN", "TEST_FIXED_POSTGRES_LOG_DSN"},
	} {
		t.Run(string(dialect.name), func(t *testing.T) {
			var driver gorm.Dialector = sqlite.Open(":memory:")
			if dialect.env != "" {
				dsn := os.Getenv(dialect.env)
				if dsn == "" {
					t.Skip(dialect.env + " is not configured")
				}
				if dialect.name == common.DatabaseTypeMySQL {
					driver = mysql.Open(dsn)
				} else {
					driver = postgres.New(postgres.Config{DSN: dsn, PreferSimpleProtocol: true})
				}
			}
			db, err := gorm.Open(driver, &gorm.Config{})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			sqlDB.SetMaxOpenConns(1)
			t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
			logDB := db
			if logDSN := os.Getenv(dialect.logEnv); logDSN != "" || dialect.name == common.DatabaseTypeSQLite {
				var logDriver gorm.Dialector = sqlite.Open(":memory:")
				if dialect.name == common.DatabaseTypeMySQL {
					logDriver = mysql.Open(logDSN)
				} else if dialect.name == common.DatabaseTypePostgreSQL {
					logDriver = postgres.New(postgres.Config{DSN: logDSN, PreferSimpleProtocol: true})
				}
				logDB, err = gorm.Open(logDriver, &gorm.Config{})
				require.NoError(t, err)
				logSQL, err := logDB.DB()
				require.NoError(t, err)
				logSQL.SetMaxOpenConns(1)
				t.Cleanup(func() { require.NoError(t, logSQL.Close()) })
			}
			oldDB, oldLogDB := model.DB, model.LOG_DB
			oldMainType, oldLogType := common.MainDatabaseType(), common.LogDatabaseType()
			model.DB, model.LOG_DB = db, logDB
			common.SetDatabaseTypes(dialect.name, dialect.name)
			t.Cleanup(func() { model.DB, model.LOG_DB = oldDB, oldLogDB; common.SetDatabaseTypes(oldMainType, oldLogType) })
			require.NoError(t, db.AutoMigrate(&model.User{}, &model.Token{}, &model.Channel{}, &model.UserSubscription{}))
			require.NoError(t, logDB.AutoMigrate(&model.Log{}))
			versionQuery := "select version()"
			if dialect.name == common.DatabaseTypeSQLite {
				versionQuery = "select sqlite_version()"
			}
			var version string
			require.NoError(t, db.Raw(versionQuery).Scan(&version).Error)
			t.Logf("database: %s", version)
			runFixedPriceAccountingCases(t, db, logDB)
			runUpstreamCostAccountingCases(t, db, logDB)
			runMeteredAccountingCases(t, db, logDB)
			runDailyBalanceReferenceCases(t, db, logDB)
		})
	}
}

func runDailyBalanceReferenceCases(t *testing.T, db, logDB *gorm.DB) {
	t.Helper()
	t.Setenv("SATELLITE_SYNC_NODES", "")
	require.NoError(t, db.AutoMigrate(&model.ChannelBalanceSample{}, &model.SystemInstance{}))
	channel := &model.Channel{Name: "daily reference", Type: constant.ChannelTypeDeepSeek, Key: "daily-reference-a\ndaily-reference-b\ndaily-reference-c", Group: "default", ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 3, MultiKeyMode: constant.MultiKeyModeWeightedUsage}}
	require.NoError(t, db.Create(channel).Error)
	t.Cleanup(func() {
		require.NoError(t, logDB.Where("channel_id = ?", channel.Id).Delete(&model.Log{}).Error)
		require.NoError(t, db.Where("channel_id = ?", channel.Id).Delete(&model.ChannelBalanceSample{}).Error)
		require.NoError(t, db.Delete(channel).Error)
	})
	a, b := channel.KeyIdentity("daily-reference-a"), channel.KeyIdentity("daily-reference-b")
	c := channel.KeyIdentity("daily-reference-c")
	channel.ChannelInfo.DailyBalanceWeighting = &model.ChannelDailyBalanceWeighting{Enabled: true}
	identities, err := channel.BalanceHistoryIdentityByKey()
	require.NoError(t, err)
	start := time.Date(2026, time.December, 4, 0, 0, 0, 0, time.FixedZone("CST", 8*3600)).Unix()
	end := start + 86400
	samples := make([]model.ChannelBalanceSample, 0, 2)
	for index, boundary := range []int64{start, end} {
		balance := "100.00"
		if index == 1 {
			balance = "90.00"
		}
		keys := []model.ChannelKeyBalance{
			{Index: 0, HistoryIdentity: identities[a], RawBalance: balance, RawCurrency: "CNY", BoundaryAt: boundary, ObservedAt: boundary + 2},
			{Index: 1, HistoryIdentity: identities[b], RawBalance: balance, RawCurrency: "CNY", BoundaryAt: boundary, ObservedAt: boundary + 3},
		}
		independentBalance := "200"
		if index == 1 {
			independentBalance = "190"
		}
		keys = append(keys, model.ChannelKeyBalance{Index: 2, HistoryIdentity: identities[c], RawBalance: independentBalance, RawCurrency: "CNY", BoundaryAt: boundary, ObservedAt: boundary + 4})
		encoded, err := common.Marshal(keys)
		require.NoError(t, err)
		// A slow final key can finish after the boundary tolerance without
		// invalidating earlier keys' correctly timestamped observations.
		samples = append(samples, model.ChannelBalanceSample{ChannelID: channel.Id, CheckedAt: boundary + 150, KeyBalancesJSON: string(encoded), Success: true})
	}
	require.NoError(t, db.Create(&samples).Error)
	logs := make([]model.Log, 0, 2)
	for index, identity := range []string{a, b} {
		other, err := common.Marshal(map[string]any{"cache_tokens": 0, "stream_status": map[string]string{"status": "ok"}, "admin_info": map[string]any{"official_usage_key_identity": identity, "usage_billing_path": "billing-usage-openai", "cost": map[string]int{"cost_quota": 0}}})
		require.NoError(t, err)
		kind := model.LogTypeConsume
		if index == 1 {
			kind = model.LogTypeTestConsume
		}
		logs = append(logs, model.Log{ChannelId: channel.Id, CreatedAt: start + 3600, Type: kind, ModelName: "deepseek-flash", PromptTokens: (index + 1) * 1_000_000, IsStream: true, Other: string(other)})
	}
	require.NoError(t, logDB.Create(&logs).Error)
	outside := []model.Log{
		{ChannelId: channel.Id, CreatedAt: start, Type: model.LogTypeError, Other: `{}`},
		{ChannelId: channel.Id, CreatedAt: end + 120, Type: model.LogTypeError, Other: `{}`},
	}
	require.NoError(t, logDB.Create(&outside).Error)
	result, err := reconcileDailyWeightChannel(t.Context(), channel, start, end, end+3600)
	require.NoError(t, err)
	require.Len(t, result.Accounts, 2, "matching start/end balances merge; a different balance remains independent")
	assert.Equal(t, "ready", result.Status)
	assert.Equal(t, map[string]int{a: 350, b: 350, c: 1000}, result.Weights, "external account usage 7:10 is split across two shared Keys without doubling its weight")
	for _, account := range result.Accounts {
		assert.Equal(t, "ready", account.Status)
		if slices.Contains(account.KeyIdentities, a) {
			assert.ElementsMatch(t, []string{a, b}, account.KeyIdentities)
			assert.Equal(t, "3", account.GatewayUsage, "ordinary and test calls use official prices despite configured zero cost")
			assert.Equal(t, "7", account.ExternalUsage)
			assert.EqualValues(t, 2, account.Requests)
		} else {
			assert.Equal(t, "10", account.ExternalUsage)
		}
	}
	channel.ChannelInfo.MultiKeyStatusList = map[int]int{1: common.ChannelStatusManuallyDisabled}
	result, err = reconcileDailyWeightChannel(t.Context(), channel, start, end, end+3600)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{a: 700, b: 1, c: 1000}, result.Weights, "disabled credentials still count in account consumption but do not dilute its available routing share")
	channel.ChannelInfo.MultiKeyStatusList = nil
	for _, tc := range []struct {
		name, sharedEnd, otherEnd, status string
		weights                           map[string]int
	}{
		{"zero external usage retains the prior rule", "97", "200", "no_external_usage", nil},
		{"official usage cannot exceed balance decline", "98", "200", "balance_mismatch", nil},
		{"idle accounts retain a nonzero routing floor", "90", "200", "ready", map[string]int{a: 1000, b: 1000, c: 1}},
		{"recharge does not become negative external usage", "101", "190", "balance_increased", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var keys []model.ChannelKeyBalance
			require.NoError(t, common.UnmarshalJsonStr(samples[1].KeyBalancesJSON, &keys))
			keys[0].RawBalance, keys[1].RawBalance, keys[2].RawBalance = tc.sharedEnd, tc.sharedEnd, tc.otherEnd
			encoded, err := common.Marshal(keys)
			require.NoError(t, err)
			require.NoError(t, db.Model(&model.ChannelBalanceSample{}).Where("id = ?", samples[1].ID).Update("key_balances_json", string(encoded)).Error)
			got, err := reconcileDailyWeightChannel(t.Context(), channel, start, end, end+3600)
			require.NoError(t, err)
			assert.Equal(t, tc.status, got.Status)
			assert.Equal(t, tc.weights, got.Weights)
		})
	}
	require.NoError(t, db.Model(&model.ChannelBalanceSample{}).Where("id = ?", samples[1].ID).Update("key_balances_json", samples[1].KeyBalancesJSON).Error)
	t.Run("existing 24 hour balances seed provisional weights", func(t *testing.T) {
		// The historical monitoring representation predates per-Key native
		// currency and observation timestamps. Its existing CNY amounts remain
		// usable, but must not be presented as exact midnight observations.
		require.NoError(t, logDB.Delete(&outside).Error)
		for index, sample := range samples {
			var keys []model.ChannelKeyBalance
			require.NoError(t, common.UnmarshalJsonStr(sample.KeyBalancesJSON, &keys))
			for keyIndex := range keys {
				amount, err := decimal.NewFromString(keys[keyIndex].RawBalance)
				require.NoError(t, err)
				balance := amount.InexactFloat64()
				keys[keyIndex].Balance = &balance
				keys[keyIndex].RawBalance, keys[keyIndex].RawCurrency = "", ""
				keys[keyIndex].ObservedAt, keys[keyIndex].BoundaryAt = 0, 0
			}
			encoded, err := common.Marshal(keys)
			require.NoError(t, err)
			require.NoError(t, db.Model(&model.ChannelBalanceSample{}).Where("id = ?", sample.ID).Update("key_balances_json", string(encoded)).Error)
			defer func() {
				require.NoError(t, db.Model(&model.ChannelBalanceSample{}).Where("id = ?", samples[index].ID).Updates(map[string]any{"key_balances_json": samples[index].KeyBalancesJSON, "checked_at": samples[index].CheckedAt}).Error)
			}()
		}
		got, err := reconcileHistoricalDailyWeights(t.Context(), channel, end+3600)
		require.NoError(t, err)
		require.Equal(t, "ready", got.Status)
		assert.Equal(t, "history_24h", got.Source)
		assert.Equal(t, start+150, got.StartedAt)
		assert.Equal(t, end+150, got.EndedAt)
		assert.Equal(t, map[string]int{a: 350, b: 350, c: 1000}, got.Weights)
		for _, account := range got.Accounts {
			assert.Equal(t, "normalized_cny_history", account.Evidence)
		}
		t.Run("direct search and fetch do not block all account weights", func(t *testing.T) {
			tools := make([]model.Log, 0, 2)
			for _, call := range []struct{ identity, path, model string }{
				{a, "/v1/tools/search", constant.DeepSeekSearchModel},
				{c, "/v1/tools/fetch", constant.DeepSeekFetchModel},
			} {
				metadata, err := common.Marshal(map[string]any{
					"request_path": call.path, "cache_tokens": 0,
					"admin_info": map[string]any{"usage_billing_path": usageBillingPathUpstream, "key_routing": map[string]string{"key_identity": call.identity}, "cost": map[string]int{"cost_quota": 0}},
				})
				require.NoError(t, err)
				tools = append(tools, model.Log{ChannelId: channel.Id, CreatedAt: start + 7200, Type: model.LogTypeConsume, ModelName: call.model, Other: string(metadata)})
			}
			require.NoError(t, logDB.Create(&tools).Error)
			t.Cleanup(func() { require.NoError(t, logDB.Delete(&tools).Error) })
			priced, err := reconcileHistoricalDailyWeights(t.Context(), channel, end+3600)
			require.NoError(t, err)
			require.Equal(t, "ready", priced.Status)
			assert.Equal(t, map[string]int{a: 350, b: 350, c: 1000}, priced.Weights)
			require.Len(t, priced.Accounts, 2)
			for _, account := range priced.Accounts {
				assert.Equal(t, "ready", account.Status)
				if slices.Contains(account.KeyIdentities, a) {
					assert.Equal(t, "3.005", account.GatewayUsage)
					assert.Equal(t, "6.995", account.ExternalUsage)
					assert.EqualValues(t, 3, account.Requests)
				} else {
					assert.Equal(t, "0.005", account.GatewayUsage)
					assert.Equal(t, "9.995", account.ExternalUsage)
					assert.EqualValues(t, 1, account.Requests)
				}
			}
		})
		var historicalFirst string
		require.NoError(t, db.Model(&model.ChannelBalanceSample{}).Select("key_balances_json").Where("id = ?", samples[0].ID).Scan(&historicalFirst).Error)
		var historicalKeys []model.ChannelKeyBalance
		require.NoError(t, common.UnmarshalJsonStr(historicalFirst, &historicalKeys))
		historicalKeys = slices.DeleteFunc(historicalKeys, func(key model.ChannelKeyBalance) bool { return key.Index == 1 })
		encoded, err := common.Marshal(historicalKeys)
		require.NoError(t, err)
		require.NoError(t, db.Model(&model.ChannelBalanceSample{}).Where("id = ?", samples[0].ID).Update("key_balances_json", string(encoded)).Error)
		partial, err := reconcileHistoricalDailyWeights(t.Context(), channel, end+3600)
		require.NoError(t, err)
		require.Equal(t, "ready", partial.Status)
		assert.Equal(t, map[string]int{a: 900, b: 950, c: 1000}, partial.Weights)
		assert.InDelta(t, 1.0/3, float64(partial.Weights[b])/float64(partial.Weights[a]+partial.Weights[b]+partial.Weights[c]), 0.001,
			"missing opening history preserves the prior target share instead of starving the new Key")
		for _, account := range partial.Accounts {
			if slices.Contains(account.KeyIdentities, b) {
				assert.Equal(t, "incomplete_history", account.Status)
				assert.Equal(t, "retained_target_share", account.Evidence)
				assert.Empty(t, account.StartBalance)
				assert.EqualValues(t, 1, account.UnconfirmedRequests)
			} else {
				assert.True(t, account.ExternalUsageUpperBound)
			}
		}
		require.NoError(t, db.Model(&model.ChannelBalanceSample{}).Where("id = ?", samples[0].ID).Update("key_balances_json", historicalFirst).Error)
		legacyMetadata, err := common.Marshal(map[string]any{"cache_tokens": 0, "admin_info": map[string]any{"usage_billing_path": "upstream", "key_routing": map[string]string{"key_identity": a}}})
		require.NoError(t, err)
		require.NoError(t, logDB.Model(&model.Log{}).Where("id = ?", logs[0].Id).Updates(map[string]any{"is_stream": false, "other": string(legacyMetadata)}).Error)
		unknownMetadata, err := common.Marshal(map[string]any{"status_code": 422, "admin_info": map[string]any{"key_routing": map[string]string{"key_identity": a}}})
		require.NoError(t, err)
		unknown := model.Log{ChannelId: channel.Id, CreatedAt: start + 7200, Type: model.LogTypeError, ModelName: "deepseek-flash", Other: string(unknownMetadata)}
		require.NoError(t, logDB.Create(&unknown).Error)
		estimated, err := reconcileHistoricalDailyWeights(t.Context(), channel, end+3600)
		require.NoError(t, err)
		require.Equal(t, "ready", estimated.Status)
		for _, account := range estimated.Accounts {
			if slices.Contains(account.KeyIdentities, a) {
				assert.Equal(t, "3", account.GatewayUsage)
				assert.Equal(t, "7", account.ExternalUsage)
				assert.EqualValues(t, 1, account.EstimatedRequests)
				assert.EqualValues(t, 1, account.UnconfirmedRequests)
				assert.True(t, account.ExternalUsageUpperBound)
			}
		}
		require.NoError(t, logDB.Delete(&unknown).Error)
		require.NoError(t, logDB.Model(&model.Log{}).Where("id = ?", logs[0].Id).Updates(map[string]any{"is_stream": logs[0].IsStream, "other": logs[0].Other}).Error)
		require.NoError(t, logDB.Model(&model.Log{}).Where("id = ?", logs[0].Id).Update("model_name", "unknown-native-price").Error)
		unpriced, err := reconcileHistoricalDailyWeights(t.Context(), channel, end+3600)
		require.NoError(t, err)
		assert.Equal(t, "usage_incomplete", unpriced.Status, "unknown successful pricing cannot be silently counted as external consumption")
		assert.Empty(t, unpriced.Weights)
		require.NoError(t, logDB.Model(&model.Log{}).Where("id = ?", logs[0].Id).Update("model_name", logs[0].ModelName).Error)
		// Persisted routing provenance survives a later waiting state. A
		// completed calendar day can then replace the provisional allocation.
		require.NoError(t, db.Model(channel).Update("channel_info", channel.ChannelInfo).Error)
		got.Day, got.AppliedDay, got.AppliedSource = "2026-12-04", "2026-12-04", got.Source
		got.AppliedStartedAt, got.AppliedEndedAt = got.StartedAt, got.EndedAt
		require.NoError(t, model.SaveChannelDailyWeights(t.Context(), channel, got))
		waiting := &model.ChannelDailyWeightResult{Day: "2026-12-05", Source: "calendar_day", CheckedAt: end + 7200, Status: "waiting_boundaries"}
		require.NoError(t, model.SaveChannelDailyWeights(t.Context(), channel, waiting))
		assert.Equal(t, "history_24h", waiting.AppliedSource)
		assert.Equal(t, got.AppliedStartedAt, waiting.AppliedStartedAt)
		assert.Equal(t, got.AppliedEndedAt, waiting.AppliedEndedAt)
		assert.Equal(t, got.Weights, waiting.Weights)
		calendar := *got
		calendar.Day, calendar.AppliedDay = "2026-12-05", "2026-12-05"
		calendar.Source, calendar.AppliedSource = "calendar_day", "calendar_day"
		calendar.CheckedAt = end + 10800
		require.NoError(t, model.SaveChannelDailyWeights(t.Context(), channel, &calendar))
		var stored model.Channel
		require.NoError(t, db.First(&stored, channel.Id).Error)
		require.NotNil(t, stored.ChannelInfo.DailyBalanceWeights)
		assert.Equal(t, "calendar_day", stored.ChannelInfo.DailyBalanceWeights.AppliedSource)
		require.NoError(t, db.Model(channel).Update("channel_info", channel.ChannelInfo).Error)
		// Neither a shorter history nor an entirely absent usage history
		// establishes a full-day allocation.
		require.NoError(t, db.Model(&model.ChannelBalanceSample{}).Where("id = ?", samples[1].ID).Update("checked_at", end+149).Error)
		got, err = reconcileHistoricalDailyWeights(t.Context(), channel, end+3600)
		require.NoError(t, err)
		assert.Equal(t, "incomplete_history", got.Status)
		require.NoError(t, db.Model(&model.ChannelBalanceSample{}).Where("id = ?", samples[1].ID).Update("checked_at", end+150).Error)
		require.NoError(t, logDB.Model(&model.Log{}).Where("channel_id = ?", channel.Id).Update("created_at", start).Error)
		got, err = reconcileHistoricalDailyWeights(t.Context(), channel, end+3600)
		require.NoError(t, err)
		assert.Equal(t, "usage_incomplete", got.Status)
		for _, log := range logs {
			require.NoError(t, logDB.Model(&model.Log{}).Where("id = ?", log.Id).Update("created_at", log.CreatedAt).Error)
		}
	})
	broken := logs[0]
	broken.Id = 0
	broken.Type = model.LogTypeError
	broken.PromptTokens = 0
	require.NoError(t, logDB.Create(&broken).Error)
	result, err = reconcileDailyWeightChannel(t.Context(), channel, start, end, end+3600)
	require.NoError(t, err)
	assert.Equal(t, "usage_incomplete", result.Status, "an error record with discarded usage does not prove the upstream call was free")
	require.NoError(t, logDB.Delete(&broken).Error)
	require.NoError(t, db.Delete(&samples[0]).Error)
	result, err = reconcileDailyWeightChannel(t.Context(), channel, start, end, end+3600)
	require.NoError(t, err)
	assert.Equal(t, "waiting_boundaries", result.Status, "hourly history cannot invent a missing midnight reading")
	t.Setenv("SATELLITE_SYNC_NODES", `{"daily-reference-peer":"synthetic-only"}`)
	info := SystemInstanceInfo{ConsumeLogging: &model.SatelliteConsumeLogging{Enabled: true, Since: start - 1}, SatelliteSync: &SatelliteSyncProgress{
		Logs:   SatelliteSyncLaneProgress{UpdatedAt: end + 3600, PendingCount: common.GetPointer(int64(0)), OldestPendingAt: common.GetPointer(int64(0)), LastSuccessAt: end - 3600},
		Traces: SatelliteSyncLaneProgress{PendingCount: common.GetPointer(int64(100000)), ErrorCode: "sync_failed"},
	}}
	require.NoError(t, model.UpsertSystemInstance("daily-reference-peer", info, end-86400, end+3600))
	t.Cleanup(func() {
		require.NoError(t, db.Where("node_name = ?", "daily-reference-peer").Delete(&model.SystemInstance{}).Error)
	})
	complete, err := dailyWeightLogsComplete(end+3600, start, end+120)
	require.NoError(t, err)
	assert.True(t, complete, "a fresh empty model-log queue is complete even without new requests after midnight; trace backlog is independent")
	info.ConsumeLogging.Since = start + 1
	require.NoError(t, model.UpsertSystemInstance("daily-reference-peer", info, end-86400, end+3600))
	complete, err = dailyWeightLogsComplete(end+3600, start, end+120)
	require.NoError(t, err)
	assert.False(t, complete, "an empty queue cannot prove usage while the satellite was still waiting to enable consumption logs")
	complete, err = dailyWeightLogEvidenceComplete(end+3600, start, end+120, true)
	require.NoError(t, err)
	assert.True(t, complete, "provisional historical observations do not require a newly introduced logging-since proof to predate the history")
	info.ConsumeLogging.Since = start - 1
	info.SatelliteSync.Logs.PendingCount = common.GetPointer(int64(1))
	info.SatelliteSync.Logs.OldestPendingAt = common.GetPointer(end - 1)
	require.NoError(t, model.UpsertSystemInstance("daily-reference-peer", info, end-86400, end+3600))
	complete, err = dailyWeightLogsComplete(end+3600, start, end+120)
	require.NoError(t, err)
	assert.False(t, complete, "prior-day model logs must arrive before adjusting weights")
	complete, err = dailyWeightLogEvidenceComplete(end+3600, start, end+120, true)
	require.NoError(t, err)
	assert.False(t, complete, "historical seeding still waits for relevant model logs to arrive")
}

func runFixedPriceAccountingCases(t *testing.T, db, logDB *gorm.DB) {
	t.Helper()
	const mixed = `len <= 32000 ? tier("short", fixed(0.01)) : tier("long", p * 2)`
	const flat = `tier("request", fixed(0.01))`
	const startingQuota = 2_000_000
	const imageExpression = `tier("standard", p * 5 + cr * 1.25 + img * 8 + img_cr * 2 + c * 30)`
	imageUsage := &dto.Usage{PromptTokens: 1000, CompletionTokens: 100, TotalTokens: 1100,
		PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 300, ImageTokens: 600, CachedTokensDetails: &dto.CachedTokenDetails{ImageTokens: common.GetPointer(200)}}}
	operation_setting.SetToolPriceForTest("fixed_billing_tool", 4)
	t.Cleanup(func() { operation_setting.DeleteToolPriceForTest("fixed_billing_tool") })
	for index, tc := range []struct {
		name, expression                          string
		estimate                                  int
		usage                                     *dto.Usage
		audio, stream, refund, insufficient, tool bool
		realtime, reserveInsufficient             bool
		wallet, outboundImages, retryReservation  int
		groupRatio                                float64
		want                                      int
		unit                                      billingexpr.BillingUnit
		requestedImages, actualImages             int
	}{
		{name: "missing usage charges once", expression: flat, want: 5000, unit: billingexpr.BillingUnitRequest},
		{name: "zero usage charges once", expression: flat, usage: &dto.Usage{}, want: 5000, unit: billingexpr.BillingUnitRequest},
		{name: "stream charges once", expression: flat, stream: true, usage: &dto.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120}, want: 5000, unit: billingexpr.BillingUnitRequest},
		{name: "audio zero usage charges once", expression: flat, audio: true, usage: &dto.Usage{}, want: 5000, unit: billingexpr.BillingUnitRequest},
		{name: "audio missing usage charges once", expression: flat, audio: true, want: 5000, unit: billingexpr.BillingUnitRequest},
		{name: "token reservation refunds to fixed price", expression: mixed, estimate: 50000, usage: &dto.Usage{PromptTokens: 100, TotalTokens: 100}, want: 5000, unit: billingexpr.BillingUnitRequest},
		{name: "fixed reservation settles token fallback", expression: mixed, estimate: 100, usage: &dto.Usage{PromptTokens: 50000, TotalTokens: 50000}, want: 50000, unit: billingexpr.BillingUnitToken},
		{name: "missing usage uses estimated token fallback", expression: mixed, estimate: 50000, want: 50000, unit: billingexpr.BillingUnitToken},
		{name: "evaluation error retains fixed reservation metadata", expression: `p == 50 ? tier("error", param("missing") * p + img_cr * 2) : tier("request", fixed(0.01))`, estimate: 100, usage: &dto.Usage{PromptTokens: 50, TotalTokens: 50}, want: 5000, unit: billingexpr.BillingUnitRequest},
		{name: "explicit zero remains free", expression: `tier("free", fixed(0))`, usage: &dto.Usage{PromptTokens: 100, TotalTokens: 100}, unit: billingexpr.BillingUnitRequest},
		{name: "multipliers and separate tool surcharge", expression: flat + ` * (param("fast") == true ? 2 : 1)`, groupRatio: 1.5, tool: true, want: 18000, unit: billingexpr.BillingUnitRequest},
		{name: "failed request refunds exactly once", expression: flat, refund: true},
		{name: "insufficient wallet never reserves tokens", expression: flat, insufficient: true},
		{name: "image cache stream settles usage and refunds unused reservation", expression: imageExpression, estimate: 10000, usage: imageUsage, stream: true, want: 4113, unit: billingexpr.BillingUnitToken},
		{name: "audio settlement records image cache billing inputs", expression: imageExpression, estimate: 10000, usage: imageUsage, audio: true, want: 4113, unit: billingexpr.BillingUnitToken},
		{name: "realtime records actual expression inputs", expression: imageExpression, estimate: 10000, usage: imageUsage, realtime: true, want: 4000, unit: billingexpr.BillingUnitToken},
		{name: "image cache insufficient wallet never reserves tokens", expression: imageExpression, estimate: 10000, insufficient: true},
		{name: "image quantity refunds missing images", expression: `tier("image", fixed(0.04)) * image_count`, requestedImages: 3, actualImages: 2, want: 40000, unit: billingexpr.BillingUnitRequest},
		{name: "image quantity keeps request when actual missing", expression: `tier("image", fixed(0.04)) * image_count`, requestedImages: 3, want: 60000, unit: billingexpr.BillingUnitRequest},
		{name: "image quantity zero price stays free", expression: `tier("image", fixed(0)) * image_count`, requestedImages: 3, actualImages: 2, unit: billingexpr.BillingUnitRequest},
		{name: "image quantity failure refunds reservation", expression: `tier("image", fixed(0.04)) * image_count`, requestedImages: 3, refund: true},
		{name: "image quantity exceeds one-image wallet before submission", expression: `tier("image", fixed(0.04)) * image_count`, requestedImages: 4, wallet: 20000, insufficient: true},
		{name: "image override reserves extra quantity", expression: `tier("image", fixed(0.04)) * image_count`, requestedImages: 1, outboundImages: 4, want: 80000, unit: billingexpr.BillingUnitRequest},
		{name: "image override cannot exceed remaining wallet", expression: `tier("image", fixed(0.04)) * image_count`, requestedImages: 1, outboundImages: 4, wallet: 40000, reserveInsufficient: true, refund: true},
		{name: "task retry holds a pricier channel and refunds all of it", expression: flat, retryReservation: 40000, refund: true},
		{name: "task retry cannot exceed remaining wallet", expression: flat, retryReservation: 40000, wallet: 20000, reserveInsufficient: true, refund: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quota := startingQuota
			if tc.insufficient {
				quota = 1
			}
			if tc.wallet > 0 {
				quota = tc.wallet
			}
			user := model.User{Username: fmt.Sprintf("fixed_billing_%d", index), Quota: quota, Status: common.UserStatusEnabled}
			require.NoError(t, db.Create(&user).Error)
			token := model.Token{UserId: user.Id, Key: fmt.Sprintf("fixed-billing-test-%d", index), Name: "fixed-billing", RemainQuota: startingQuota, Status: common.TokenStatusEnabled}
			require.NoError(t, db.Create(&token).Error)
			channel := model.Channel{Name: "fixed-billing", Key: "unused", Status: common.ChannelStatusEnabled}
			require.NoError(t, db.Create(&channel).Error)
			t.Cleanup(func() {
				require.NoError(t, logDB.Where("user_id = ?", user.Id).Delete(&model.Log{}).Error)
				require.NoError(t, db.Unscoped().Delete(&token).Error)
				require.NoError(t, db.Unscoped().Delete(&user).Error)
				require.NoError(t, db.Unscoped().Delete(&channel).Error)
			})
			group := tc.groupRatio
			if group == 0 {
				group = 1
			}
			request := &billingexpr.RequestInput{Body: []byte(`{"fast":true}`)}
			if tc.requestedImages > 0 {
				request.ImageCount = &tc.requestedImages
			}
			cost, trace, err := billingexpr.RunExprWithRequest(tc.expression, billingexpr.TokenParams{P: float64(tc.estimate), Len: float64(tc.estimate)}, *request)
			require.NoError(t, err)
			reservation, err := billingexpr.QuotaRoundStrict(cost / 1_000_000 * common.QuotaPerUnit * group)
			require.NoError(t, err)
			snapshot := &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprString: tc.expression, ExprHash: billingexpr.ExprHashString(tc.expression), QuotaPerUnit: common.QuotaPerUnit, GroupRatio: group, EstimatedTier: trace.MatchedTier, EstimatedBillingUnit: trace.BillingUnit, EstimatedFixedPrice: trace.FixedPrice, EstimatedQuotaAfterGroup: reservation}
			snapshot.EstimatedImageCount = trace.ImageCount
			info := &relaycommon.RelayInfo{UserId: user.Id, TokenId: token.Id, TokenKey: token.Key, ChannelMeta: &relaycommon.ChannelMeta{ChannelId: channel.Id}, OriginModelName: "fixed-test", UsingGroup: "default", UserGroup: "default", UserSetting: dto.UserSetting{BillingPreference: "wallet_only"}, ForcePreConsume: true, StartTime: time.Now(), IsStream: tc.stream, RelayFormat: types.RelayFormatOpenAI, PriceData: hosttypes.PriceData{GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: group}}, TieredBillingSnapshot: snapshot, BillingRequestInput: request}
			info.SetEstimatePromptTokens(tc.estimate)
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
			if tc.expression == imageExpression {
				ctx.Request.URL.Path = "/v1/images/generations"
				info.RelayMode = relayconstant.RelayModeImagesGenerations
			}
			apiErr := PreConsumeBilling(ctx, reservation, info)
			if tc.insufficient {
				require.NotNil(t, apiErr)
				assert.Equal(t, types.ErrorCodeInsufficientUserQuota, apiErr.GetErrorCode())
			} else {
				require.Nil(t, apiErr)
				held, err := model.GetUserQuota(user.Id, true)
				require.NoError(t, err)
				assert.Equal(t, quota-reservation, held)
				if tc.outboundImages > 0 {
					reserveErr := PrepareImageBillingForRequest(ctx, info, tc.outboundImages)
					if tc.reserveInsufficient {
						require.NotNil(t, reserveErr)
						assert.Equal(t, types.ErrorCodeInsufficientUserQuota, reserveErr.GetErrorCode())
						assert.Equal(t, reservation, info.Billing.GetPreConsumedQuota())
					} else {
						require.Nil(t, reserveErr)
						assert.Equal(t, tc.want, info.Billing.GetPreConsumedQuota())
					}
				}
				if tc.retryReservation > 0 {
					retryErr := PreConsumeBilling(ctx, tc.retryReservation, info)
					if tc.reserveInsufficient {
						require.NotNil(t, retryErr)
						assert.Equal(t, types.ErrorCodeInsufficientUserQuota, retryErr.GetErrorCode())
						assert.Equal(t, reservation, info.Billing.GetPreConsumedQuota())
					} else {
						require.Nil(t, retryErr)
						assert.Equal(t, tc.retryReservation, info.Billing.GetPreConsumedQuota())
					}
				}
				if tc.refund {
					refunded := make(chan struct{}, 1)
					const callback = "fixed_billing_refund_observed"
					require.NoError(t, db.Callback().Update().After("gorm:commit_or_rollback_transaction").Register(callback, func(tx *gorm.DB) {
						if tx.Statement.Table == "tokens" && tx.Error == nil {
							select {
							case refunded <- struct{}{}:
							default:
							}
						}
					}))
					t.Cleanup(func() { require.NoError(t, db.Callback().Update().Remove(callback)) })
					info.Billing.Refund(ctx)
					info.Billing.Refund(ctx)
					select {
					case <-refunded:
					case <-time.After(5 * time.Second):
						t.Fatal("refund did not finish")
					}
				} else {
					info.UpdateImageCount(int64(tc.actualImages))
					if tc.tool {
						info.ResponsesUsageInfo = &relaycommon.ResponsesUsageInfo{BuiltInTools: map[string]*relaycommon.BuildInToolInfo{"fixed_billing_tool": {CallCount: 1}}}
					}
					if tc.realtime {
						PostWssConsumeQuota(ctx, info, info.OriginModelName, &dto.RealtimeUsage{
							InputTokens: tc.usage.PromptTokens, OutputTokens: tc.usage.CompletionTokens, TotalTokens: tc.usage.TotalTokens,
						}, nil)
					} else if tc.audio {
						PostAudioConsumeQuota(ctx, info, tc.usage, nil)
					} else {
						PostTextConsumeQuota(ctx, info, tc.usage, nil)
					}
					require.NoError(t, info.Billing.Settle(tc.want), "a repeated settlement must not charge again")
					var log model.Log
					require.NoError(t, logDB.Where("user_id = ?", user.Id).Take(&log).Error)
					assert.Equal(t, tc.want, log.Quota)
					assert.Equal(t, tc.stream, log.IsStream)
					assert.NotContains(t, log.Content, "nothing was charged")
					var other map[string]any
					require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
					assert.Equal(t, string(tc.unit), other["billing_unit"])
					if tc.requestedImages > 0 {
						count := tc.actualImages
						if count == 0 {
							count = tc.requestedImages
							if tc.outboundImages > 0 {
								count = tc.outboundImages
							}
						}
						assert.Equal(t, float64(count), other["image_count"])
						assert.Equal(t, tc.requestedImages, *request.ImageCount, "actual count must not mutate the frozen request")
					}
					if tc.expression == imageExpression {
						billable, ok := other["billing_tokens"].(map[string]any)
						require.True(t, ok)
						if tc.realtime {
							assert.Equal(t, float64(0), other["image_cache_tokens"])
							assert.Equal(t, float64(1000), billable["p"])
							assert.Equal(t, float64(0), billable["cr"])
							assert.Equal(t, float64(0), billable["img"])
						} else {
							if !tc.audio {
								assert.Equal(t, float64(300), other["cache_tokens"])
							}
							assert.Equal(t, float64(200), other["image_cache_tokens"])
							assert.Equal(t, float64(300), billable["p"])
							assert.Equal(t, float64(100), billable["cr"])
							assert.Equal(t, float64(400), billable["img"])
						}
					} else if tc.unit == billingexpr.BillingUnitToken {
						billable, ok := other["billing_tokens"].(map[string]any)
						require.True(t, ok)
						assert.Equal(t, float64(50000), billable["p"])
						assert.Equal(t, common.QuotaPerUnit, other["billing_quota_per_unit"])
						assert.NotContains(t, other, "image_cache_tokens")
					} else {
						assert.NotContains(t, other, "billing_tokens")
						assert.NotContains(t, other, "image_cache_tokens")
					}
					if tc.unit == billingexpr.BillingUnitRequest {
						assert.Contains(t, other, "fixed_price")
					} else {
						assert.NotContains(t, other, "fixed_price")
					}
				}
			}
			require.NoError(t, db.First(&user, user.Id).Error)
			require.NoError(t, db.First(&token, token.Id).Error)
			assert.Equal(t, quota-tc.want, user.Quota)
			assert.Equal(t, startingQuota-tc.want, token.RemainQuota)
			assert.Equal(t, tc.want, user.UsedQuota)
			assert.Equal(t, tc.want, token.UsedQuota)
			if !tc.refund && !tc.insufficient {
				assert.Equal(t, 1, user.RequestCount)
			}
		})
	}
}

func runMeteredAccountingCases(t *testing.T, db, logDB *gorm.DB) {
	t.Helper()
	const startingQuota = 2_000_000
	for index, tc := range []struct {
		name, expression                   string
		unit                               billingexpr.BillingUnit
		estimate, actual, want             int
		group, costRatio, wantBase         float64
		refund, insufficient, missingUsage bool
		fallback                           bool
	}{
		{name: "OCR pages refund maximum reservation with RMB group discount", expression: `tier("page", fixed(0.0015)) * document_pages`, unit: billingexpr.BillingUnitPage, estimate: 1000, actual: 3, group: 0.2, costRatio: 1, wantBase: 2250, want: 450},
		{name: "ASR seconds settle without tokens", expression: `tier("second", fixed(0.0001)) * audio_seconds`, unit: billingexpr.BillingUnitSecond, estimate: 120, actual: 3, group: 2, costRatio: 1.1, wantBase: 150, want: 300},
		{name: "TTS characters preserve explicit zero upstream cost", expression: `tier("character", fixed(0.00015)) * speech_characters`, unit: billingexpr.BillingUnitCharacter, estimate: 10000, actual: 7, group: 0.2, costRatio: 0, wantBase: 525, want: 105},
		{name: "measured usage needs no token usage object", expression: `tier("page", fixed(0.0015)) * document_pages`, unit: billingexpr.BillingUnitPage, estimate: 1000, actual: 3, group: 0.2, costRatio: 1, wantBase: 2250, want: 450, missingUsage: true},
		{name: "free group still records real upstream cost", expression: `tier("page", fixed(0.0015)) * document_pages`, unit: billingexpr.BillingUnitPage, estimate: 1000, actual: 3, group: 0, costRatio: 1, wantBase: 2250},
		{name: "zero unit price stays free", expression: `tier("page", fixed(0)) * document_pages`, unit: billingexpr.BillingUnitPage, estimate: 1000, actual: 3, group: 0.2, costRatio: 1},
		{name: "zero actual quantity releases entire reservation", expression: `tier("character", fixed(0.00015)) * speech_characters`, unit: billingexpr.BillingUnitCharacter, estimate: 10000, actual: 0, group: 0.2, costRatio: 1},
		{name: "evaluation failure keeps reservation and used accounting", expression: `document_pages == 3 ? tier("error", param("missing") * p) : tier("page", fixed(0.0015)) * document_pages`, unit: billingexpr.BillingUnitPage, estimate: 1000, actual: 3, group: 0.2, costRatio: 1, want: 150000, fallback: true},
		{name: "failed upload refunds once", expression: `tier("page", fixed(0.0015)) * document_pages`, unit: billingexpr.BillingUnitPage, estimate: 1000, group: 0.2, refund: true},
		{name: "insufficient quota rejects before submission", expression: `tier("second", fixed(0.0001)) * audio_seconds`, unit: billingexpr.BillingUnitSecond, estimate: 120, group: 2, insufficient: true},
	} {
		t.Run("metered "+tc.name, func(t *testing.T) {
			wallet := startingQuota
			if tc.insufficient {
				wallet = 1
			}
			user := model.User{Username: fmt.Sprintf("metered_billing_%d", index), Quota: wallet, Status: common.UserStatusEnabled}
			require.NoError(t, db.Create(&user).Error)
			token := model.Token{UserId: user.Id, Key: fmt.Sprintf("metered-billing-test-%d", index), Name: "metered-billing", RemainQuota: startingQuota, Status: common.TokenStatusEnabled}
			require.NoError(t, db.Create(&token).Error)
			channel := model.Channel{Name: "metered-billing", Key: "unused", Status: common.ChannelStatusEnabled}
			require.NoError(t, db.Create(&channel).Error)
			t.Cleanup(func() {
				require.NoError(t, logDB.Where("user_id = ?", user.Id).Delete(&model.Log{}).Error)
				require.NoError(t, db.Unscoped().Delete(&token).Error)
				require.NoError(t, db.Unscoped().Delete(&user).Error)
				require.NoError(t, db.Unscoped().Delete(&channel).Error)
			})
			request := &billingexpr.RequestInput{MeteredUsage: &billingexpr.MeteredUsage{Unit: tc.unit, Count: tc.estimate}}
			cost, trace, err := billingexpr.RunExprWithRequest(tc.expression, billingexpr.TokenParams{}, *request)
			require.NoError(t, err)
			reservation, err := billingexpr.QuotaRoundStrict(cost / 1_000_000 * common.QuotaPerUnit * tc.group)
			require.NoError(t, err)
			snapshot := &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprString: tc.expression, ExprHash: billingexpr.ExprHashString(tc.expression), QuotaPerUnit: common.QuotaPerUnit, GroupRatio: tc.group, EstimatedTier: trace.MatchedTier, EstimatedBillingUnit: trace.BillingUnit, EstimatedFixedPrice: trace.FixedPrice, EstimatedMeteredUsage: trace.MeteredUsage, EstimatedQuotaAfterGroup: reservation}
			info := &relaycommon.RelayInfo{UserId: user.Id, TokenId: token.Id, TokenKey: token.Key, ChannelMeta: &relaycommon.ChannelMeta{ChannelId: channel.Id}, OriginModelName: "metered-test", UsingGroup: "default", UserGroup: "default", UserSetting: dto.UserSetting{BillingPreference: "wallet_only"}, ForcePreConsume: true, StartTime: time.Now(), RelayFormat: types.RelayFormatOpenAI, PriceData: hosttypes.PriceData{GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: tc.group}}, TieredBillingSnapshot: snapshot, BillingRequestInput: request, UpstreamCostRatio: &tc.costRatio}
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest("POST", "/v1/tools/ocr", nil)
			apiErr := PreConsumeBilling(ctx, reservation, info)
			if tc.insufficient {
				require.NotNil(t, apiErr)
				assert.Equal(t, types.ErrorCodeInsufficientUserQuota, apiErr.GetErrorCode())
			} else {
				require.Nil(t, apiErr)
				require.NoError(t, db.First(&user, user.Id).Error)
				require.NoError(t, db.First(&token, token.Id).Error)
				assert.Equal(t, wallet-reservation, user.Quota)
				assert.Equal(t, startingQuota-reservation, token.RemainQuota)
				if tc.refund {
					refunded := make(chan struct{}, 1)
					const callback = "metered_billing_refund_observed"
					require.NoError(t, db.Callback().Update().After("gorm:commit_or_rollback_transaction").Register(callback, func(tx *gorm.DB) {
						if tx.Statement.Table == "tokens" && tx.Error == nil {
							select {
							case refunded <- struct{}{}:
							default:
							}
						}
					}))
					t.Cleanup(func() { require.NoError(t, db.Callback().Update().Remove(callback)) })
					info.Billing.Refund(ctx)
					info.Billing.Refund(ctx)
					select {
					case <-refunded:
					case <-time.After(5 * time.Second):
						t.Fatal("metered refund did not finish")
					}
				} else {
					info.BillingMeteredUsage = &billingexpr.MeteredUsage{Unit: tc.unit, Count: tc.actual}
					usage := &dto.Usage{}
					if tc.missingUsage {
						usage = nil
					}
					PostTextConsumeQuota(ctx, info, usage, nil)
					require.NoError(t, info.Billing.Settle(tc.want), "repeat settlement must not charge again")
					assert.Equal(t, tc.estimate, request.MeteredUsage.Count, "settlement must not change the frozen request quantity")
					assert.Equal(t, tc.estimate, snapshot.EstimatedMeteredUsage.Count)
					var log model.Log
					require.NoError(t, logDB.Where("user_id = ?", user.Id).Take(&log).Error)
					assert.Equal(t, tc.want, log.Quota)
					assert.Zero(t, log.PromptTokens)
					assert.Zero(t, log.CompletionTokens)
					assert.NotContains(t, log.Content, "nothing was charged")
					var other map[string]any
					require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
					assert.Equal(t, string(tc.unit), other["billing_unit"])
					measured, ok := other["metered_usage"].(map[string]any)
					require.True(t, ok)
					assert.Equal(t, string(tc.unit), measured["unit"])
					admin, _ := other["admin_info"].(map[string]any)
					if tc.fallback {
						assert.Equal(t, float64(tc.estimate), measured["count"])
						assert.Equal(t, true, other["metered_usage_estimated"])
						assert.NotContains(t, admin, "cost", "failed evaluation has no confirmed cost basis")
					} else {
						assert.Equal(t, float64(tc.actual), measured["count"])
						upstreamCost, ok := admin["cost"].(map[string]any)
						require.True(t, ok)
						assert.InDelta(t, tc.wantBase, upstreamCost["base_quota"], 1e-8)
						assert.InDelta(t, tc.wantBase*tc.costRatio, upstreamCost["cost_quota"], 1e-8)
						assert.InDelta(t, float64(tc.want)-tc.wantBase*tc.costRatio, upstreamCost["profit_quota"], 1e-8)
					}
				}
			}
			require.NoError(t, db.First(&user, user.Id).Error)
			require.NoError(t, db.First(&token, token.Id).Error)
			require.NoError(t, db.First(&channel, channel.Id).Error)
			assert.Equal(t, wallet-tc.want, user.Quota)
			assert.Equal(t, startingQuota-tc.want, token.RemainQuota)
			assert.Equal(t, tc.want, user.UsedQuota)
			assert.Equal(t, tc.want, token.UsedQuota)
			assert.Equal(t, int64(tc.want), channel.UsedQuota)
			if !tc.refund && !tc.insufficient {
				assert.Equal(t, 1, user.RequestCount)
			} else {
				assert.Zero(t, user.RequestCount)
			}
		})
	}
}

func TestUpstreamCostEstimateBounds(t *testing.T) {
	for _, value := range []float64{-1, 10001, math.Inf(1), math.Inf(-1), math.NaN()} {
		settings := dto.ChannelSettings{UpstreamCostRatio: &value}
		assert.Error(t, settings.ValidateUpstreamCostRatio())
	}
	for _, value := range []float64{0, 1.3, 10000} {
		settings := dto.ChannelSettings{UpstreamCostRatio: &value}
		require.NoError(t, settings.ValidateUpstreamCostRatio())
		channel := model.Channel{}
		channel.SetSetting(settings)
		require.NoError(t, channel.ValidateSettings())
		assert.Equal(t, value, *channel.GetSetting().UpstreamCostRatio)
	}
	for _, value := range []string{`{"upstream_cost_ratio":-1}`, `{"upstream_cost_ratio":10001}`} {
		channel := model.Channel{Setting: &value}
		assert.Error(t, channel.ValidateSettings())
	}
	for _, tc := range []struct {
		base, ratio float64
		revenue     int
		free        int64
	}{
		{base: -1, ratio: 1.3}, {base: math.NaN(), ratio: 1.3}, {base: math.Inf(1), ratio: 1.3},
		{base: common.MaxQuota + 1, ratio: 0}, {base: common.MaxQuota, ratio: 2},
		{base: 1, ratio: math.NaN()}, {base: 1, ratio: -1}, {base: 1, ratio: 10001}, {base: 1, ratio: 1.3, revenue: -1},
		{base: 100, ratio: 0, revenue: 100, free: -1}, {base: 100, ratio: 0, revenue: 100, free: 101},
	} {
		other := model.NewLogOther()
		appendUpstreamCostInfo(&relaycommon.RelayInfo{UpstreamCostRatio: &tc.ratio, FreeQuotaConsumed: tc.free}, other, tc.base, tc.revenue)
		assert.NotContains(t, other.JSONString(), "cost_quota", "invalid cost must remain unknown")
	}
	for _, tc := range []struct {
		name, source  string
		free, wallet  int64
		ratio, profit float64
	}{
		{"free DeepSeek", "free_allowance", 100, 0, 0, 0},
		{"partial allowance", "free_allowance", 60, 40, 0.1, 30},
		{"paid subscription", "subscription", 0, 0, 0.1, 90},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &relaycommon.RelayInfo{BillingSource: tc.source, UpstreamCostRatio: &tc.ratio, FreeQuotaConsumed: tc.free, WalletQuotaDeducted: tc.wallet}
			other := model.NewLogOther()
			appendBillingInfo(info, other)
			appendUpstreamCostInfo(info, other, 100, 100)
			var stored struct {
				FreeQuota   int64 `json:"free_quota"`
				WalletQuota int64 `json:"wallet_quota_deducted"`
				Admin       struct {
					Cost struct {
						FreeQuota int64   `json:"free_quota"`
						Cost      float64 `json:"cost_quota"`
						Revenue   int64   `json:"revenue_quota"`
						Profit    float64 `json:"profit_quota"`
					} `json:"cost"`
				} `json:"admin_info"`
			}
			require.NoError(t, common.UnmarshalJsonStr(other.JSONString(), &stored))
			assert.Equal(t, tc.free, stored.FreeQuota)
			assert.Equal(t, tc.wallet, stored.WalletQuota)
			assert.Equal(t, tc.free, stored.Admin.Cost.FreeQuota)
			assert.Equal(t, tc.ratio*100, stored.Admin.Cost.Cost)
			assert.Equal(t, 100-tc.free, stored.Admin.Cost.Revenue)
			assert.Equal(t, tc.profit, stored.Admin.Cost.Profit)
		})
	}
}

type failedCostSettlement struct{ relaycommon.BillingSettler }

func (failedCostSettlement) Settle(int) error { return fmt.Errorf("test settlement failure") }

func runUpstreamCostAccountingCases(t *testing.T, db, logDB *gorm.DB) {
	t.Helper()
	const startingQuota = 2_000_000
	const expression = `tier("base", p * 3 + c * 15 + cr * 0.3)`
	operation_setting.SetToolPriceForTest("cost_test_tool", 4)
	t.Cleanup(func() { operation_setting.DeleteToolPriceForTest("cost_test_tool") })
	for index, tc := range []struct {
		name, expression                                  string
		group, ratio, base                                float64
		quota                                             int
		claude, audio, realtime, stream, tool, small      bool
		unset, missing, local, probe, unknown, zeroUsage  bool
		estimated, settlementFailed, interrupted, keyCost bool
		imagePlaceholder, openRouterLegacy                bool
	}{
		{name: "legacy cache base", group: 2, ratio: 1.3, base: 2865, quota: 5730},
		{name: "expression cache stream", expression: expression, stream: true, group: 2, ratio: 1.3, base: 2865, quota: 5730},
		{name: "Claude cache input", expression: expression, claude: true, group: 2, ratio: 1.3, base: 2865, quota: 5730},
		{name: "legacy OpenRouter keeps inclusive input for monitoring", openRouterLegacy: true, group: 2, ratio: 1.3, base: 2865, quota: 5730},
		{name: "free group retains upstream cost", expression: expression, group: 0, ratio: 1.3, base: 2865},
		{name: "legacy free group retains upstream cost", group: 0, ratio: 1.3, base: 2865},
		{name: "explicit free upstream", expression: expression, group: 2, ratio: 0, base: 2865, quota: 5730},
		{name: "unconfigured cost stays unknown", group: 2, quota: 5730, unset: true, unknown: true},
		{name: "tiny request preserves fractional cost", group: 2, ratio: 1.3, small: true, base: 0.1, quota: 1},
		{name: "image placeholder never becomes measured tokens", group: 2, ratio: 1.3, small: true, base: 0.1, quota: 1, imagePlaceholder: true},
		{name: "request price and tool surcharge", expression: `tier("request", fixed(0.01))`, group: 2, ratio: 1.3, tool: true, base: 7000, quota: 14000},
		{name: "free group tool-only request retains cost", group: 0, ratio: 1.3, tool: true, zeroUsage: true, base: 2000},
		{name: "audio actual usage", group: 2, ratio: 1.3, audio: true, base: 3000, quota: 6000},
		{name: "audio missing usage is not a zero token sample", group: 2, ratio: 1.3, audio: true, missing: true, unknown: true},
		{name: "audio local estimate is not provider usage", group: 2, ratio: 1.3, audio: true, local: true, unknown: true, quota: 6000},
		{name: "audio typed estimate is not provider usage", group: 2, ratio: 1.3, audio: true, estimated: true, unknown: true, quota: 6000},
		{name: "realtime actual usage", group: 2, ratio: 1.3, realtime: true, base: 3000, quota: 6000},
		{name: "audio expression", expression: expression, group: 2, ratio: 1.3, audio: true, base: 2865, quota: 5730},
		{name: "realtime expression", expression: expression, group: 2, ratio: 1.3, realtime: true, base: 2865, quota: 5730},
		{name: "key override text", group: 2, ratio: 0.25, base: 2865, quota: 5730, keyCost: true},
		{name: "free key expression", expression: expression, group: 2, ratio: 0, base: 2865, quota: 5730, keyCost: true},
		{name: "key override audio", group: 2, ratio: 0.25, audio: true, base: 3000, quota: 6000, keyCost: true},
		{name: "key override realtime", group: 2, ratio: 0.25, realtime: true, base: 3000, quota: 6000, keyCost: true},
		{name: "missing upstream usage", group: 2, ratio: 1.3, missing: true, unknown: true},
		{name: "local estimate records estimated cost", group: 2, ratio: 1.3, local: true, base: 2865, quota: 5730},
		{name: "billing usage estimate records estimated cost", group: 2, ratio: 1.3, estimated: true, base: 2865, quota: 5730},
		{name: "disconnected Claude stream records estimated cost", expression: `tier("standard", p * 4 + c * 20 + cr * 0.2 + cc * 5 + cc1h * 8)`, group: 2, ratio: 1.3, local: true, claude: true, stream: true, interrupted: true, base: 254066, quota: 508132},
		{name: "failed settlement has no known revenue", group: 2, ratio: 1.3, settlementFailed: true, unknown: true, quota: 5730},
		{name: "probe has no sale or profit", group: 2, ratio: 1.3, probe: true, unknown: true, quota: 5730},
		{name: "expression failure is unknown", expression: `p == 1000 ? tier("invalid", param("missing") * p) : tier("request", fixed(0.01))`, group: 2, ratio: 1.3, unknown: true, quota: 10000},
	} {
		t.Run("cost "+tc.name, func(t *testing.T) {
			user := model.User{Username: fmt.Sprintf("upstream_cost_%d", index), Quota: startingQuota, Status: common.UserStatusEnabled}
			require.NoError(t, db.Create(&user).Error)
			token := model.Token{UserId: user.Id, Key: fmt.Sprintf("upstream-cost-%d", index), RemainQuota: startingQuota, Status: common.TokenStatusEnabled}
			require.NoError(t, db.Create(&token).Error)
			channel := model.Channel{Name: "upstream-cost", Key: "unused", Status: common.ChannelStatusEnabled}
			channelRatio := tc.ratio
			if tc.keyCost {
				channelRatio = 9
			}
			channel.SetSetting(dto.ChannelSettings{UpstreamCostRatio: &channelRatio})
			require.NoError(t, channel.ValidateSettings())
			require.NoError(t, db.Create(&channel).Error)
			if tc.keyCost {
				channel.ChannelInfo.KeyCostRatios = map[string]float64{channel.KeyIdentity(channel.Key): tc.ratio}
				require.NoError(t, db.Model(&channel).Update("channel_info", channel.ChannelInfo).Error)
			}
			t.Cleanup(func() {
				require.NoError(t, logDB.Where("user_id = ?", user.Id).Delete(&model.Log{}).Error)
				require.NoError(t, db.Unscoped().Delete(&token).Error)
				require.NoError(t, db.Unscoped().Delete(&user).Error)
				require.NoError(t, db.Unscoped().Delete(&channel).Error)
			})
			var persisted model.Channel
			require.NoError(t, db.First(&persisted, channel.Id).Error)
			frozenRatio := persisted.UpstreamCostRatioForKey(persisted.Key)
			info := &relaycommon.RelayInfo{
				UserId: user.Id, TokenId: token.Id, TokenKey: token.Key, ChannelMeta: &relaycommon.ChannelMeta{ChannelId: channel.Id},
				OriginModelName: "upstream-cost-test", UsingGroup: "default", UserGroup: "default", UserSetting: dto.UserSetting{BillingPreference: "wallet_only"},
				ForcePreConsume: true, StartTime: time.Now(), IsStream: tc.stream, IsChannelTest: tc.probe, RelayFormat: types.RelayFormatOpenAI,
				PriceData:         hosttypes.PriceData{ModelRatio: 1.5, CompletionRatio: 5, CacheRatio: 0.1, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: tc.group}},
				UpstreamCostRatio: frozenRatio,
			}
			if tc.unset {
				info.UpstreamCostRatio = nil
			}
			if tc.openRouterLegacy {
				info.ChannelType = constant.ChannelTypeOpenRouter
				info.FinalRequestRelayFormat = types.RelayFormatClaude
			}
			usage := &dto.Usage{PromptTokens: 1000, CompletionTokens: 200, TotalTokens: 1200, PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 100, TextTokens: 1000}, CompletionTokenDetails: dto.OutputTokenDetails{TextTokens: 200}}
			if tc.claude {
				usage.PromptTokens, usage.TotalTokens, usage.UsageSemantic = 900, 1100, "anthropic"
			}
			if tc.interrupted {
				usage = &dto.Usage{PromptTokens: 127033, TotalTokens: 127033, UsageSemantic: "anthropic"}
			}
			if tc.small {
				usage = &dto.Usage{PromptTokens: 1, TotalTokens: 1}
				info.PriceData.ModelRatio = 0.1
			}
			if tc.zeroUsage {
				usage = &dto.Usage{}
			}
			if tc.estimated {
				usage.BillingUsage = dto.NewOpenAIChatBillingUsage(usage)
				usage.BillingUsage.Estimated = true
			}
			reservation := 0
			if tc.expression != "" {
				snap := makeSnapshot(tc.expression, tc.group, 0, 0)
				cost, trace, err := billingexpr.RunExpr(tc.expression, billingexpr.TokenParams{})
				require.NoError(t, err)
				reservation = billingexpr.QuotaRound(cost / 1_000_000 * common.QuotaPerUnit * tc.group)
				snap.EstimatedQuotaAfterGroup, snap.EstimatedTier, snap.EstimatedBillingUnit = reservation, trace.MatchedTier, trace.BillingUnit
				info.TieredBillingSnapshot = snap
			}
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
			ctx.Set("username", user.Username)
			require.Nil(t, PreConsumeBilling(ctx, reservation, info))
			if tc.settlementFailed {
				info.Billing = failedCostSettlement{info.Billing}
			}
			// Editing the channel after reservation must not rewrite this request's cost.
			persisted.SetSetting(dto.ChannelSettings{UpstreamCostRatio: common.GetPointer(9.0)})
			require.NoError(t, db.Model(&model.Channel{}).Where("id = ?", channel.Id).Update("setting", persisted.Setting).Error)
			if tc.tool {
				info.ResponsesUsageInfo = &relaycommon.ResponsesUsageInfo{BuiltInTools: map[string]*relaycommon.BuildInToolInfo{"cost_test_tool": {CallCount: 1}}}
			}
			if tc.local {
				common.SetContextKey(ctx, constant.ContextKeyLocalCountTokens, true)
			}
			if tc.missing {
				usage = nil
			}
			switch {
			case tc.realtime:
				PostWssConsumeQuota(ctx, info, info.OriginModelName, &dto.RealtimeUsage{InputTokens: usage.PromptTokens, OutputTokens: usage.CompletionTokens, TotalTokens: usage.TotalTokens, InputTokenDetails: usage.PromptTokensDetails, OutputTokenDetails: usage.CompletionTokenDetails}, nil)
			case tc.audio:
				PostAudioConsumeQuota(ctx, info, usage, nil)
			default:
				if tc.imagePlaceholder {
					info.KeyUsageReservation = &keyusage.Reservation{ID: "image-routing-fixture", ChannelID: channel.Id, KeyIdentity: channel.KeyIdentity(channel.Key)}
					PostTextConsumeQuota(ctx, info, usage, nil, &dto.Usage{})
					require.NotNil(t, info.KeyUsageObservation)
					assert.Zero(t, info.KeyUsageObservation.InputTokens)
					assert.Zero(t, info.KeyUsageObservation.OutputTokens)
					require.NotNil(t, info.KeyUsageObservation.CostUSD)
					assert.InDelta(t, tc.base*tc.ratio/common.QuotaPerUnit, *info.KeyUsageObservation.CostUSD, 1e-12)
				} else {
					PostTextConsumeQuota(ctx, info, usage, nil)
				}
			}
			if tc.realtime || tc.probe || tc.missing || tc.local || tc.estimated || tc.imagePlaceholder || tc.zeroUsage {
				assert.False(t, info.PerformanceTokenUsage.Recorded, "absent, estimated, synthetic, and excluded usage must not lower request-token distributions")
			} else {
				want := relaycommon.PerformanceTokenUsage{Input: 1000, Output: 200, CacheRead: 100, Recorded: true}
				if tc.small {
					want = relaycommon.PerformanceTokenUsage{Input: 1, Recorded: true}
				}
				assert.Equal(t, want, info.PerformanceTokenUsage, "metrics retain physical tokens including cache, independent of billing prices and settlement success")
			}
			var log model.Log
			require.NoError(t, logDB.Where("user_id = ?", user.Id).Take(&log).Error)
			assert.Equal(t, tc.quota, log.Quota)
			require.NoError(t, db.First(&user, user.Id).Error)
			charged := tc.quota
			if tc.settlementFailed {
				charged = reservation
			}
			assert.Equal(t, startingQuota-charged, user.Quota, "cost must never alter the user charge")
			var other map[string]any
			require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
			admin, _ := other["admin_info"].(map[string]any)
			if tc.unknown {
				assert.NotContains(t, admin, "cost")
			} else {
				cost, ok := admin["cost"].(map[string]any)
				require.True(t, ok)
				assert.InDelta(t, tc.base, cost["base_quota"], 1e-9)
				assert.InDelta(t, tc.base*tc.ratio, cost["cost_quota"], 1e-9)
				assert.InDelta(t, float64(tc.quota)-tc.base*tc.ratio, cost["profit_quota"], 1e-9)
				assert.Equal(t, float64(tc.quota), cost["revenue_quota"])
				assert.Equal(t, tc.ratio, cost["cost_ratio"])
				assert.Equal(t, true, cost["estimated"])
			}
			userLogs, _, err := model.GetUserLogs(user.Id, model.LogFilter{}, 0, 10)
			require.NoError(t, err)
			require.Len(t, userLogs, 1)
			assert.NotContains(t, userLogs[0].Other, "cost_quota")
			assert.NotContains(t, userLogs[0].Other, "profit_quota")
			tokenLogs, err := model.GetLogByTokenId(token.Id)
			require.NoError(t, err)
			require.Len(t, tokenLogs, 1)
			assert.NotContains(t, tokenLogs[0].Other, "cost_quota")
		})
	}
}

func TestCalculateTextQuotaSummaryUnifiedForClaudeSemantic(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	usage := &dto.Usage{
		PromptTokens:     1000,
		CompletionTokens: 200,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens:         100,
			CachedCreationTokens: 50,
		},
		ClaudeCacheCreation5mTokens: 10,
		ClaudeCacheCreation1hTokens: 20,
	}

	priceData := hosttypes.PriceData{
		ModelRatio:           1,
		CompletionRatio:      2,
		CacheRatio:           0.1,
		CacheCreationRatio:   1.25,
		CacheCreation5mRatio: 1.25,
		CacheCreation1hRatio: 2,
		GroupRatioInfo: hosttypes.GroupRatioInfo{
			GroupRatio: 1,
		},
	}

	chatRelayInfo := &relaycommon.RelayInfo{
		RelayFormat:             types.RelayFormatOpenAI,
		FinalRequestRelayFormat: types.RelayFormatClaude,
		OriginModelName:         "claude-3-7-sonnet",
		PriceData:               priceData,
		StartTime:               time.Now(),
	}
	messageRelayInfo := &relaycommon.RelayInfo{
		RelayFormat:             types.RelayFormatClaude,
		FinalRequestRelayFormat: types.RelayFormatClaude,
		OriginModelName:         "claude-3-7-sonnet",
		PriceData:               priceData,
		StartTime:               time.Now(),
	}

	chatSummary := calculateTextQuotaSummary(ctx, chatRelayInfo, usage)
	messageSummary := calculateTextQuotaSummary(ctx, messageRelayInfo, usage)

	require.Equal(t, messageSummary.Quota, chatSummary.Quota)
	require.Equal(t, messageSummary.CacheCreationTokens5m, chatSummary.CacheCreationTokens5m)
	require.Equal(t, messageSummary.CacheCreationTokens1h, chatSummary.CacheCreationTokens1h)
	require.True(t, chatSummary.IsClaudeUsageSemantic)
	require.Equal(t, 1488, chatSummary.Quota)
}

func TestCalculateTextQuotaSummaryUsesSplitClaudeCacheCreationRatios(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:             types.RelayFormatOpenAI,
		FinalRequestRelayFormat: types.RelayFormatClaude,
		OriginModelName:         "claude-3-7-sonnet",
		PriceData: hosttypes.PriceData{
			ModelRatio:           1,
			CompletionRatio:      1,
			CacheRatio:           0,
			CacheCreationRatio:   1,
			CacheCreation5mRatio: 2,
			CacheCreation1hRatio: 3,
			GroupRatioInfo: hosttypes.GroupRatioInfo{
				GroupRatio: 1,
			},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     100,
		CompletionTokens: 0,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedCreationTokens: 10,
		},
		ClaudeCacheCreation5mTokens: 2,
		ClaudeCacheCreation1hTokens: 3,
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	// 100 + remaining(5)*1 + 2*2 + 3*3 = 118
	require.Equal(t, 118, summary.Quota)
}

func TestCalculateTextQuotaSummaryUsesAnthropicUsageSemanticFromUpstreamUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "claude-3-7-sonnet",
		PriceData: hosttypes.PriceData{
			ModelRatio:           1,
			CompletionRatio:      2,
			CacheRatio:           0.1,
			CacheCreationRatio:   1.25,
			CacheCreation5mRatio: 1.25,
			CacheCreation1hRatio: 2,
			GroupRatioInfo: hosttypes.GroupRatioInfo{
				GroupRatio: 1,
			},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     1000,
		CompletionTokens: 200,
		UsageSemantic:    "anthropic",
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens:         100,
			CachedCreationTokens: 50,
		},
		ClaudeCacheCreation5mTokens: 10,
		ClaudeCacheCreation1hTokens: 20,
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	require.True(t, summary.IsClaudeUsageSemantic)
	require.Equal(t, "anthropic", summary.UsageSemantic)
	require.Equal(t, 1488, summary.Quota)
}

func TestCalculateTextQuotaSummaryUsesClaudeBillingUsageBeforeTopLevelUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "claude-3-7-sonnet",
		PriceData: hosttypes.PriceData{
			ModelRatio:           1,
			CompletionRatio:      2,
			CacheRatio:           0.1,
			CacheCreationRatio:   1.25,
			CacheCreation5mRatio: 1.25,
			CacheCreation1hRatio: 2,
			GroupRatioInfo:       hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     999,
		CompletionTokens: 999,
		TotalTokens:      1998,
		BillingUsage: dto.NewClaudeMessagesBillingUsage(&dto.ClaudeUsage{
			InputTokens:              70,
			CacheReadInputTokens:     30,
			CacheCreationInputTokens: 20,
			OutputTokens:             7,
			CacheCreation: &dto.ClaudeCacheCreationUsage{
				Ephemeral5mInputTokens: 12,
				Ephemeral1hInputTokens: 8,
			},
		}),
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, effectiveBillingUsage(usage))

	require.True(t, summary.IsClaudeUsageSemantic)
	require.Equal(t, dto.BillingUsageSemanticAnthropic, summary.UsageSemantic)
	require.Equal(t, 70, summary.PromptTokens)
	require.Equal(t, 7, summary.CompletionTokens)
	require.Equal(t, 30, summary.CacheTokens)
	require.Equal(t, 20, summary.CacheCreationTokens)
	require.Equal(t, 12, summary.CacheCreationTokens5m)
	require.Equal(t, 8, summary.CacheCreationTokens1h)
	require.Equal(t, 118, summary.Quota)
}

func TestCalculateTextQuotaSummaryUsesGeminiBillingUsageBeforeTopLevelUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "gemini-2.5-flash",
		PriceData: hosttypes.PriceData{
			ModelRatio:      1,
			CompletionRatio: 2,
			CacheRatio:      0.1,
			GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     999,
		CompletionTokens: 999,
		TotalTokens:      1998,
		BillingUsage: dto.NewGeminiChatBillingUsage(&dto.GeminiUsageMetadata{
			PromptTokenCount:        100,
			ToolUsePromptTokenCount: 5,
			CandidatesTokenCount:    20,
			ThoughtsTokenCount:      3,
			TotalTokenCount:         128,
			CachedContentTokenCount: 7,
		}),
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, effectiveBillingUsage(usage))

	require.False(t, summary.IsClaudeUsageSemantic)
	require.Equal(t, dto.BillingUsageSemanticGemini, summary.UsageSemantic)
	require.Equal(t, 105, summary.PromptTokens)
	require.Equal(t, 23, summary.CompletionTokens)
	require.Equal(t, 7, summary.CacheTokens)
	require.Equal(t, 128, summary.TotalTokens)
	require.Equal(t, 145, summary.Quota)
}

func TestCalculateTextQuotaSummaryUsesOpenAIBillingUsageBeforeTopLevelUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatClaude,
		OriginModelName: "gpt-4o",
		PriceData: hosttypes.PriceData{
			ModelRatio:      1,
			CompletionRatio: 2,
			GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     999,
		CompletionTokens: 999,
		TotalTokens:      1998,
		BillingUsage: dto.NewOpenAIChatBillingUsage(&dto.Usage{
			PromptTokens:     80,
			CompletionTokens: 9,
			TotalTokens:      89,
		}),
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, effectiveBillingUsage(usage))

	require.False(t, summary.IsClaudeUsageSemantic)
	require.Equal(t, dto.BillingUsageSemanticOpenAI, summary.UsageSemantic)
	require.Equal(t, 80, summary.PromptTokens)
	require.Equal(t, 9, summary.CompletionTokens)
	require.Equal(t, 89, summary.TotalTokens)
	require.Equal(t, 98, summary.Quota)
}

func TestCalculateTextQuotaSummaryUsesOpenAIResponsesInputTokenDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "gpt-4o",
		PriceData: hosttypes.PriceData{
			ModelRatio:      1,
			CompletionRatio: 2,
			CacheRatio:      0.25,
			GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	responsesUsage := &dto.Usage{
		InputTokens:  100,
		OutputTokens: 10,
		TotalTokens:  110,
		InputTokensDetails: &dto.InputTokenDetails{
			CachedTokens: 40,
		},
	}
	convertedUsage := &dto.Usage{
		PromptTokens:     100,
		CompletionTokens: 10,
		TotalTokens:      110,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 40,
		},
		BillingUsage: dto.NewOpenAIResponsesBillingUsage(responsesUsage),
	}

	effectiveUsage := effectiveBillingUsage(convertedUsage)
	require.Equal(t, 40, effectiveUsage.PromptTokensDetails.CachedTokens)
	require.Zero(t, convertedUsage.BillingUsage.OpenAIUsage.PromptTokensDetails.CachedTokens)

	summary := calculateTextQuotaSummary(ctx, relayInfo, effectiveUsage)
	require.Equal(t, 40, summary.CacheTokens)
	// 60 uncached input + 40*0.25 cached input + 10*2 output = 90.
	require.Equal(t, 90, summary.Quota)
}

func TestUsageFromOpenAIBillingUsageNormalizesCacheDetailsWithoutOverwritingCanonicalValues(t *testing.T) {
	responsesUsage := &dto.Usage{
		InputTokens:          100,
		OutputTokens:         10,
		PromptCacheHitTokens: 55,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 8,
			TextTokens:   12,
		},
		InputTokensDetails: &dto.InputTokenDetails{
			CachedTokens:         40,
			CachedCreationTokens: 5,
			CacheWriteTokens:     6,
			TextTokens:           60,
			ImageTokens:          7,
			AudioTokens:          9,
		},
	}

	billingUsage := dto.NewOpenAIResponsesBillingUsage(responsesUsage)
	usage := effectiveBillingUsage(&dto.Usage{BillingUsage: billingUsage})

	require.Equal(t, 8, usage.PromptTokensDetails.CachedTokens)
	require.Equal(t, 5, usage.PromptTokensDetails.CachedCreationTokens)
	require.Equal(t, 6, usage.PromptTokensDetails.CacheWriteTokens)
	require.Equal(t, 12, usage.PromptTokensDetails.TextTokens)
	require.Equal(t, 7, usage.PromptTokensDetails.ImageTokens)
	require.Equal(t, 9, usage.PromptTokensDetails.AudioTokens)
	require.Zero(t, billingUsage.OpenAIUsage.PromptTokensDetails.CachedCreationTokens)
}

func TestUsageFromOpenAIBillingUsageFallsBackToPromptCacheHitTokens(t *testing.T) {
	usage := effectiveBillingUsage(&dto.Usage{
		BillingUsage: dto.NewOpenAIChatBillingUsage(&dto.Usage{
			PromptTokens:         100,
			CompletionTokens:     10,
			PromptCacheHitTokens: 35,
		}),
	})

	require.Equal(t, 35, usage.PromptTokensDetails.CachedTokens)
}

func TestCalculateTextQuotaSummaryNormalizesOpenAIResponsesBillingUsageDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatClaude,
		OriginModelName: "gpt-5.6-sol",
		PriceData: hosttypes.PriceData{
			ModelRatio:         1,
			CompletionRatio:    2,
			CacheRatio:         0.5,
			CacheCreationRatio: 2,
			GroupRatioInfo:     hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	responsesDetails := dto.InputTokenDetails{
		CachedTokens:     80,
		CacheWriteTokens: 10,
		TextTokens:       100,
	}
	usage := &dto.Usage{
		PromptTokens:     999,
		CompletionTokens: 999,
		BillingUsage: dto.NewOpenAIResponsesBillingUsage(&dto.Usage{
			InputTokens:        100,
			OutputTokens:       10,
			TotalTokens:        110,
			InputTokensDetails: &responsesDetails,
		}),
	}

	effectiveUsage := effectiveBillingUsage(usage)
	summary := calculateTextQuotaSummary(ctx, relayInfo, effectiveUsage)

	require.Equal(t, dto.BillingUsageSourceOAIResponses, effectiveUsage.UsageSource)
	require.Equal(t, responsesDetails, effectiveUsage.PromptTokensDetails)
	require.Equal(t, 100, summary.PromptTokens)
	require.Equal(t, 10, summary.CompletionTokens)
	require.Equal(t, 80, summary.CacheTokens)
	require.Equal(t, 10, summary.CacheCreationTokens)
	// (100-80-10) + 80*0.5 + 10*2 + 10*2 = 90
	require.Equal(t, 90, summary.Quota)
}

func TestReportedReasoningTokensForConsumeLog(t *testing.T) {
	for _, tc := range []struct {
		name  string
		usage *dto.Usage
		want  int
	}{
		{"chat", &dto.Usage{CompletionTokens: 20, CompletionTokenDetails: dto.OutputTokenDetails{ReasoningTokens: 5}}, 5},
		{"responses", &dto.Usage{BillingUsage: dto.NewOpenAIResponsesBillingUsage(&dto.Usage{OutputTokens: 17, OutputTokensDetails: &dto.OutputTokenDetails{ReasoningTokens: 7}})}, 7},
		{"gemini", &dto.Usage{BillingUsage: dto.NewGeminiChatBillingUsage(&dto.GeminiUsageMetadata{CandidatesTokenCount: 12, ThoughtsTokenCount: 4})}, 4},
		{"anthropic no breakdown", &dto.Usage{BillingUsage: dto.NewClaudeMessagesBillingUsage(&dto.ClaudeUsage{OutputTokens: 5})}, 0},
		{"reasoning absent", &dto.Usage{CompletionTokens: 9}, 0},
		{"exceeds output", &dto.Usage{CompletionTokens: 5, CompletionTokenDetails: dto.OutputTokenDetails{ReasoningTokens: 9}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usage := effectiveBillingUsage(tc.usage)
			require.NotNil(t, usage)
			other := model.NewLogOther()
			appendTextReasoningTokens(other, usage, usage.CompletionTokens)
			if tc.want == 0 {
				assert.NotContains(t, other.Snapshot(), "reasoning_tokens")
			} else {
				other.SetAdmin("private", true)
				for _, role := range []int{common.RoleCommonUser, common.RoleAdminUser} {
					record := &model.Log{Other: other.JSONString()}
					model.FormatLogList([]*model.Log{record}, role, true)
					var fields map[string]any
					require.NoError(t, common.UnmarshalJsonStr(record.Other, &fields))
					assert.Equal(t, float64(tc.want), fields["reasoning_tokens"])
					assert.Equal(t, role == common.RoleAdminUser, fields["admin_info"] != nil)
				}
			}
		})
	}
}

func TestUsageBillingPathForLog(t *testing.T) {
	require.Equal(t, usageBillingPathAnthropic, usageBillingPathForLog(true, &dto.Usage{
		BillingUsage: dto.NewClaudeMessagesBillingUsage(&dto.ClaudeUsage{InputTokens: 1}),
	}))
	invalidBillingUsage := &dto.Usage{
		PromptTokens: 1,
		BillingUsage: &dto.BillingUsage{
			Source:   dto.BillingUsageSourceClaudeMessages,
			Semantic: dto.BillingUsageSemanticAnthropic,
		},
	}
	require.Equal(t, usageBillingPathLocal, usageBillingPathForLog(true, invalidBillingUsage))
	require.Equal(t, usageBillingPathUpstream, usageBillingPathForLog(false, invalidBillingUsage))
	require.Equal(t, usageBillingPathUpstream, usageBillingPathForLog(false, &dto.Usage{}))
	require.Equal(t, usageBillingPathOpenAI, usageBillingPathForLog(false, &dto.Usage{
		BillingUsage: dto.NewOpenAIChatBillingUsage(&dto.Usage{PromptTokens: 1}),
	}))
	require.Equal(t, usageBillingPathAnthropic, usageBillingPathForLog(false, &dto.Usage{
		BillingUsage: dto.NewClaudeMessagesBillingUsage(&dto.ClaudeUsage{InputTokens: 1}),
	}))
	require.Equal(t, usageBillingPathGemini, usageBillingPathForLog(false, &dto.Usage{
		BillingUsage: dto.NewGeminiChatBillingUsage(&dto.GeminiUsageMetadata{PromptTokenCount: 1}),
	}))
	require.Equal(t, usageBillingPathGeminiEstimated, usageBillingPathForLog(true, &dto.Usage{
		BillingUsage: dto.NewEstimatedGeminiChatBillingUsage(&dto.Usage{PromptTokens: 1}),
	}))
}

func TestAppendUsageBillingPathForLogWritesAdminInfo(t *testing.T) {
	other := model.NewLogOther()
	appendUsageBillingPathForLog(other, true, &dto.Usage{
		BillingUsage: dto.NewClaudeMessagesBillingUsage(&dto.ClaudeUsage{InputTokens: 1}),
	})

	adminInfo, ok := other.Snapshot()["admin_info"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, usageBillingPathAnthropic, adminInfo["usage_billing_path"])

	other = model.NewLogOther()
	appendUsageBillingPathForLog(other, true, nil)
	adminInfo, ok = other.Snapshot()["admin_info"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, usageBillingPathLocal, adminInfo["usage_billing_path"])
}

func TestCacheWriteTokensTotal(t *testing.T) {
	t.Run("split cache creation", func(t *testing.T) {
		summary := textQuotaSummary{
			CacheCreationTokens:   50,
			CacheCreationTokens5m: 10,
			CacheCreationTokens1h: 20,
		}
		require.Equal(t, 50, cacheWriteTokensTotal(summary))
	})

	t.Run("legacy cache creation", func(t *testing.T) {
		summary := textQuotaSummary{CacheCreationTokens: 50}
		require.Equal(t, 50, cacheWriteTokensTotal(summary))
	})

	t.Run("split cache creation without aggregate remainder", func(t *testing.T) {
		summary := textQuotaSummary{
			CacheCreationTokens5m: 10,
			CacheCreationTokens1h: 20,
		}
		require.Equal(t, 30, cacheWriteTokensTotal(summary))
	})
}

func TestCalculateTextQuotaSummaryHandlesLegacyClaudeDerivedOpenAIUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "claude-3-7-sonnet",
		PriceData: hosttypes.PriceData{
			ModelRatio:           1,
			CompletionRatio:      5,
			CacheRatio:           0.1,
			CacheCreationRatio:   1.25,
			CacheCreation5mRatio: 1.25,
			CacheCreation1hRatio: 2,
			GroupRatioInfo:       hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     62,
		CompletionTokens: 95,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 3544,
		},
		ClaudeCacheCreation5mTokens: 586,
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	// 62 + 3544*0.1 + 586*1.25 + 95*5 = 1624.9 => 1624
	require.Equal(t, 1624, summary.Quota)
}

func TestCalculateTextQuotaSummaryBillsOpenAICacheWriteTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "gpt-5.1",
		PriceData: hosttypes.PriceData{
			ModelRatio:         1,
			CompletionRatio:    2,
			CacheRatio:         0.1,
			CacheCreationRatio: 1.25,
			GroupRatioInfo:     hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	t.Run("uncached remainder stays positive", func(t *testing.T) {
		usage := &dto.Usage{
			PromptTokens:     1473,
			CompletionTokens: 19,
			PromptTokensDetails: dto.InputTokenDetails{
				CacheWriteTokens: 1470,
			},
		}

		summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

		require.Equal(t, 1470, summary.CacheCreationTokens)
		// (1473-0-1470) + 1470*1.25 + 19*2 = 3 + 1837.5 + 38 = 1878.5 => 1879
		require.Equal(t, 1879, summary.Quota)
	})

	t.Run("uncached remainder clamps to zero", func(t *testing.T) {
		// Real OpenAI payload shape: cached_tokens + cache_write_tokens exceeds
		// prompt_tokens because both are unadjusted prefix counts. The negative
		// remainder must clamp to zero, never turn into a negative base charge.
		usage := &dto.Usage{
			PromptTokens:     3619,
			CompletionTokens: 36,
			PromptTokensDetails: dto.InputTokenDetails{
				CachedTokens:     2921,
				CacheWriteTokens: 3616,
			},
		}

		summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

		require.Equal(t, 3619, summary.PromptTokens)
		require.Equal(t, 3616, summary.CacheCreationTokens)
		// max(3619-2921-3616, 0) + 2921*0.1 + 3616*1.25 + 36*2 = 4884.1 => 4884
		require.Equal(t, 4884, summary.Quota)
	})
}

func TestCalculateTextQuotaSummaryBillsCacheCreationInputTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		RelayFormat:     types.RelayFormatOpenAI,
		OriginModelName: "cache-creation-input",
		PriceData: hosttypes.PriceData{
			ModelRatio:         1,
			CompletionRatio:    1,
			CacheRatio:         0.1,
			CacheCreationRatio: 1.25,
			GroupRatioInfo:     hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	t.Run("creation tokens billed at creation ratio", func(t *testing.T) {
		var usage dto.Usage
		require.NoError(t, common.Unmarshal([]byte(`{"prompt_tokens":1510,"completion_tokens":20,"total_tokens":1530,"prompt_tokens_details":{"cached_tokens":1200,"cache_creation_input_tokens":300,"cache_creation":{"ephemeral_5m_input_tokens":300}}}`), &usage))
		summary := calculateTextQuotaSummary(ctx, relayInfo, &usage)

		assert.Equal(t, 1510, summary.PromptTokens)
		assert.Equal(t, 1200, summary.CacheTokens)
		assert.Equal(t, 300, summary.CacheCreationTokens)
		assert.Zero(t, summary.CacheCreationTokens5m)
		assert.Zero(t, summary.CacheCreationTokens1h)
		// (1510-1200-300) + 1200*0.1 + 300*1.25 + 20 = 525
		assert.Equal(t, 525, summary.Quota)
	})

	t.Run("missing creation field stays in prompt price", func(t *testing.T) {
		var usage dto.Usage
		require.NoError(t, common.Unmarshal([]byte(`{"prompt_tokens":1510,"completion_tokens":20,"total_tokens":1530,"prompt_tokens_details":{"cached_tokens":1200}}`), &usage))
		summary := calculateTextQuotaSummary(ctx, relayInfo, &usage)

		assert.Zero(t, summary.CacheCreationTokens)
		// (1510-1200) + 1200*0.1 + 20 = 450
		assert.Equal(t, 450, summary.Quota)
	})

	t.Run("cache write and creation scalar take the larger count", func(t *testing.T) {
		var usage dto.Usage
		require.NoError(t, common.Unmarshal([]byte(`{"prompt_tokens":1510,"completion_tokens":20,"total_tokens":1530,"prompt_tokens_details":{"cached_tokens":1200,"cache_write_tokens":100,"cache_creation_input_tokens":300}}`), &usage))
		summary := calculateTextQuotaSummary(ctx, relayInfo, &usage)

		assert.Equal(t, 300, summary.CacheCreationTokens)
		assert.Zero(t, summary.CacheCreationTokens5m)
		assert.Zero(t, summary.CacheCreationTokens1h)
		assert.Equal(t, 525, summary.Quota)
	})
}

// OpenAI 12h cache writes bill at twice the write price and keep their own
// count in the consume log, with ratio and expression pricing alike.
func TestPostTextConsumeQuotaBillsOpenAI12hCacheWrites(t *testing.T) {
	truncate(t)
	const userID, channelID = 63, 63
	seedUser(t, userID, 1_000_000)
	seedChannel(t, channelID)
	gin.SetMode(gin.TestMode)
	// The OpenAI prompt caching guide example at gpt-6-astra prices: $10 input,
	// $1 cached, $12.50 30m write and $25 12h write per 1M tokens.
	usage := &dto.Usage{PromptTokens: 12000, TotalTokens: 12000, PromptTokensDetails: dto.InputTokenDetails{
		CachedTokens: 4000, CacheWriteTokens: 7000,
		CacheWriteTokensDetails: &dto.CacheWriteTokenDetails{TTL30mTokens: 3000, TTL12hTokens: 4000},
	}}
	for _, tc := range []struct {
		name     string
		price    hosttypes.PriceData
		expr     string
		ratio12h float64
	}{
		{"ratio", hosttypes.PriceData{ModelRatio: 5, CompletionRatio: 5, CacheRatio: 0.1, CacheCreationRatio: 1.25, CacheCreation12hRatio: 2.5}, "", 2.5},
		{"expression without cc12h", hosttypes.PriceData{}, `tier("standard", p * 10 + c * 50 + cr * 1 + cc * 12.5)`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest("POST", "/v1/responses", nil)
			tc.price.GroupRatioInfo = hosttypes.GroupRatioInfo{GroupRatio: 1}
			info := &relaycommon.RelayInfo{
				UserId:          userID,
				OriginModelName: "gpt-6-astra",
				UsingGroup:      "default",
				StartTime:       time.Now(),
				RelayFormat:     types.RelayFormatOpenAIResponses,
				ChannelMeta:     &relaycommon.ChannelMeta{ChannelId: channelID},
				PriceData:       tc.price,
			}
			if tc.expr != "" {
				info.TieredBillingSnapshot = makeSnapshot(tc.expr, 1, 0, 0)
			}

			PostTextConsumeQuota(ctx, info, usage, nil)

			log := getLastLog(t)
			require.NotNil(t, log)
			// 1000 input + 4000 cached + 3000 30m + 4000 12h writes = $0.1515.
			assert.Equal(t, 75750, log.Quota)
			var other map[string]any
			require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
			assert.Equal(t, float64(7000), other["cache_creation_tokens"])
			assert.Equal(t, float64(7000), other["cache_write_tokens"])
			assert.Equal(t, float64(4000), other["cache_creation_tokens_12h"])
			assert.Equal(t, tc.ratio12h, other["cache_creation_ratio_12h"])
		})
	}
}

func TestCalculateTextQuotaSummarySeparatesOpenRouterCacheReadFromPromptBilling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "openai/gpt-4.1",
		ChannelMeta: &relaycommon.ChannelMeta{
			ChannelType: constant.ChannelTypeOpenRouter,
		},
		PriceData: hosttypes.PriceData{
			ModelRatio:         1,
			CompletionRatio:    1,
			CacheRatio:         0.1,
			CacheCreationRatio: 1.25,
			GroupRatioInfo:     hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     2604,
		CompletionTokens: 383,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 2432,
		},
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	// OpenRouter OpenAI-format display keeps prompt_tokens as total input,
	// but billing still separates normal input from cache read tokens.
	// quota = (2604 - 2432) + 2432*0.1 + 383 = 798.2 => 798
	require.Equal(t, 2604, summary.PromptTokens)
	require.Equal(t, 798, summary.Quota)
}

func TestCalculateTextQuotaSummarySeparatesOpenRouterCacheCreationFromPromptBilling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "openai/gpt-4.1",
		ChannelMeta: &relaycommon.ChannelMeta{
			ChannelType: constant.ChannelTypeOpenRouter,
		},
		PriceData: hosttypes.PriceData{
			ModelRatio:         1,
			CompletionRatio:    1,
			CacheCreationRatio: 1.25,
			GroupRatioInfo:     hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     2604,
		CompletionTokens: 383,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedCreationTokens: 100,
		},
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	// prompt_tokens is still logged as total input, but cache creation is billed separately.
	// quota = (2604 - 100) + 100*1.25 + 383 = 3012
	require.Equal(t, 2604, summary.PromptTokens)
	require.Equal(t, 3012, summary.Quota)
}

func TestCalculateTextQuotaSummaryKeepsPrePRClaudeOpenRouterBilling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		FinalRequestRelayFormat: types.RelayFormatClaude,
		OriginModelName:         "anthropic/claude-3.7-sonnet",
		ChannelMeta: &relaycommon.ChannelMeta{
			ChannelType: constant.ChannelTypeOpenRouter,
		},
		PriceData: hosttypes.PriceData{
			ModelRatio:         1,
			CompletionRatio:    1,
			CacheRatio:         0.1,
			CacheCreationRatio: 1.25,
			GroupRatioInfo:     hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     2604,
		CompletionTokens: 383,
		PromptTokensDetails: dto.InputTokenDetails{
			CachedTokens: 2432,
		},
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	// Pre-PR PostClaudeConsumeQuota behavior for OpenRouter:
	// prompt = 2604 - 2432 = 172
	// quota = 172 + 2432*0.1 + 383 = 798.2 => 798
	require.True(t, summary.IsClaudeUsageSemantic)
	require.Equal(t, 172, summary.PromptTokens)
	require.Equal(t, 798, summary.Quota)
}

func TestComposeTieredTextQuotaKeepsToolCallSurcharges(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	// 11 $/1K => 0.011 per completed image output, matching the prior fixed low-tier charge.
	operation_setting.SetToolPriceForTest(dto.BuildInToolImageGeneration, 11.0)
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest(dto.BuildInToolImageGeneration)
	})

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "o1",
		PriceData: hosttypes.PriceData{
			ModelRatio:      1,
			CompletionRatio: 1,
			GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolWebSearchPreview: {
					CallCount: 1,
				},
				dto.BuildInToolFileSearch: {
					CallCount: 2,
				},
				dto.BuildInToolImageGeneration: {
					CallCount: 1,
				},
			},
		},
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode:               "tiered_expr",
			GroupRatio:                1,
			EstimatedQuotaBeforeGroup: 1000,
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     100,
		CompletionTokens: 50,
		TotalTokens:      150,
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)
	quota := composeTieredTextQuota(relayInfo, summary, 1000, &billingexpr.TieredResult{
		ActualQuotaBeforeGroup: 1000,
		ActualQuotaAfterGroup:  1000,
	})

	require.Equal(t, int64(13000), summary.ToolCallSurchargeQuota.Round(0).IntPart())
	require.Equal(t, 14000, quota)
}

func TestComposeTieredTextQuotaFallbackKeepsToolCallSurcharges(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "claude-3-7-sonnet",
		PriceData: hosttypes.PriceData{
			ModelRatio:      1,
			CompletionRatio: 1,
			GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1.25},
		},
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolWebSearch: {ToolName: dto.BuildInToolWebSearch, CallCount: 2},
			},
		},
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode:               "tiered_expr",
			GroupRatio:                1.25,
			EstimatedQuotaBeforeGroup: 1000,
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     100,
		CompletionTokens: 50,
		TotalTokens:      150,
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)
	quota := composeTieredTextQuota(relayInfo, summary, 1250, nil)

	require.Equal(t, int64(12500), summary.ToolCallSurchargeQuota.Round(0).IntPart())
	require.Equal(t, 13750, quota)
}

func TestComposeTieredTextQuotaErrorFallbackUsesPreConsumedQuota(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "claude-3-7-sonnet",
		PriceData: hosttypes.PriceData{
			ModelRatio:      1,
			CompletionRatio: 1,
			GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1.25},
		},
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolWebSearch: {ToolName: dto.BuildInToolWebSearch, CallCount: 2},
			},
		},
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode:               "tiered_expr",
			GroupRatio:                1.25,
			EstimatedQuotaBeforeGroup: 1000,
		},
		StartTime: time.Now(),
	}

	usage := &dto.Usage{
		PromptTokens:     100,
		CompletionTokens: 50,
		TotalTokens:      150,
	}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	// tieredResult=nil simulates a settlement error where TryTieredSettle
	// falls back to FinalPreConsumedQuota (2000), which differs from
	// EstimatedQuotaBeforeGroup * GroupRatio (1250).
	preConsumedFallback := 2000
	quota := composeTieredTextQuota(relayInfo, summary, preConsumedFallback, nil)

	require.Equal(t, int64(12500), summary.ToolCallSurchargeQuota.Round(0).IntPart())
	require.Equal(t, 14500, quota)
}

// TestTryTieredSettleRecordsClampOnOverflow guards that an oversized tiered
// settlement both saturates the quota and records the clamp on RelayInfo, so
// every consume path (text, audio, WSS) can surface it under admin_info.
func TestTryTieredSettleRecordsClampOnOverflow(t *testing.T) {
	// exprOutput = p * 1e12; quotaBeforeGroup = p*1e12 / 1e6 * 5e5 far exceeds
	// the supported single-request range and must saturate.
	exprStr := `tier("base", p * 1000000000000)`
	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "overflow-model",
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode:  "tiered_expr",
			ExprString:   exprStr,
			ExprHash:     billingexpr.ExprHashString(exprStr),
			GroupRatio:   1,
			QuotaPerUnit: 500_000,
		},
	}

	ok, quota, result := TryTieredSettle(relayInfo, billingexpr.TokenParams{P: 1_000_000_000})

	require.True(t, ok)
	require.NotNil(t, result)
	require.Equal(t, common.MaxQuota, quota, "oversized settlement must clamp, never wrap negative")
	require.NotNil(t, relayInfo.QuotaClamp, "clamp must be recorded on RelayInfo for admin auditing")
	require.Equal(t, common.QuotaClampOverflow, relayInfo.QuotaClamp.Kind)
}

// TestTryTieredSettleNoClampInRange confirms an in-range settlement leaves
// RelayInfo.QuotaClamp nil.
func TestTryTieredSettleNoClampInRange(t *testing.T) {
	exprStr := `tier("base", p * 2 + c * 10)`
	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "in-range-model",
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{
			BillingMode:  "tiered_expr",
			ExprString:   exprStr,
			ExprHash:     billingexpr.ExprHashString(exprStr),
			GroupRatio:   1,
			QuotaPerUnit: 500_000,
		},
	}

	ok, _, result := TryTieredSettle(relayInfo, billingexpr.TokenParams{P: 1000, C: 500})

	require.True(t, ok)
	require.NotNil(t, result)
	require.Nil(t, relayInfo.QuotaClamp, "in-range settlement must not record a clamp")
}

func TestCalculateTextQuotaSummaryFixedPriceAppliesImageCountOnceAndAllowsOverride(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	priceData := hosttypes.PriceData{
		ModelPrice: 0.12,
		UsePrice:   true,
		GroupRatioInfo: hosttypes.GroupRatioInfo{
			GroupRatio: 1,
		},
	}
	priceData.AddOtherRatio("n", 3)
	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "dall-e-3",
		PriceData:       priceData,
		StartTime:       time.Now(),
	}
	usage := &dto.Usage{PromptTokens: 1, TotalTokens: 1}

	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)
	require.Equal(t, 180000, summary.Quota)

	// An adaptor-reported actual count replaces the requested count rather
	// than multiplying it a second time.
	relayInfo.PriceData.AddOtherRatio("n", 2)
	summary = calculateTextQuotaSummary(ctx, relayInfo, usage)
	require.Equal(t, 120000, summary.Quota)
}

func TestCalculateTextToolCallSurchargeGeneralizedBuiltInTools(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	operation_setting.SetToolPriceForTest("my_fn", 5.0)
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest("my_fn")
	})

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "o1",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolWebSearchPreview: {CallCount: 2},
				"my_fn":                         {CallCount: 3},
				"unpriced":                      {CallCount: 5},
			},
		},
	}
	summary := &textQuotaSummary{
		ModelName:  "o1",
		GroupRatio: 1,
	}

	surcharge := calculateTextToolCallSurcharge(ctx, relayInfo, summary)
	expected := decimal.NewFromFloat((10.0*2 + 5.0*3) / 1000).Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	assert.True(t, expected.Equal(surcharge), "got %s want %s", surcharge, expected)
	require.Len(t, summary.ToolSurchargeItems, 2)
	assert.Equal(t, "my_fn", summary.ToolSurchargeItems[0].Name)
	assert.Equal(t, 3, summary.ToolSurchargeItems[0].Count)
	assert.Equal(t, 5.0, summary.ToolSurchargeItems[0].Price)
	assert.Equal(t, dto.BuildInToolWebSearchPreview, summary.ToolSurchargeItems[1].Name)
	assert.Equal(t, 2, summary.ToolSurchargeItems[1].Count)
	assert.Equal(t, 10.0, summary.ToolSurchargeItems[1].Price)
}

func TestCalculateTextToolCallSurchargeKeepsSearchPreviewFallbackWithCustomFunctions(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	operation_setting.SetToolPriceForTest("my_fn", 5)
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest("my_fn")
	})

	relayInfo := &relaycommon.RelayInfo{
		RelayMode:       relayconstant.RelayModeChatCompletions,
		OriginModelName: "gpt-4o-search-preview",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				"my_fn": {CallCount: 1},
			},
		},
	}
	summary := &textQuotaSummary{
		ModelName:  relayInfo.OriginModelName,
		GroupRatio: 1,
	}

	surcharge := calculateTextToolCallSurcharge(ctx, relayInfo, summary)

	require.Len(t, summary.ToolSurchargeItems, 2)
	assert.Equal(t, "my_fn", summary.ToolSurchargeItems[0].Name)
	assert.Equal(t, dto.BuildInToolWebSearchPreview, summary.ToolSurchargeItems[1].Name)
	expected := decimal.NewFromFloat((5.0 + 25.0) / 1000).
		Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	assert.True(t, expected.Equal(surcharge), "got %s want %s", surcharge, expected)
}

func TestCalculateTextToolCallSurchargeDoesNotInferSearchForResponses(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	relayInfo := &relaycommon.RelayInfo{
		RelayMode:       relayconstant.RelayModeResponses,
		OriginModelName: "gpt-4o-search-preview",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{},
		},
	}
	summary := &textQuotaSummary{
		ModelName:  relayInfo.OriginModelName,
		GroupRatio: 1,
	}

	surcharge := calculateTextToolCallSurcharge(ctx, relayInfo, summary)

	assert.True(t, surcharge.IsZero())
	assert.Empty(t, summary.ToolSurchargeItems)
}

// Every BuiltInTools count is bounded by MaxBillableToolCallCount at
// settlement, whatever recorded it (upstream-reported counts and per-item
// counts alike).
func TestCalculateTextToolCallSurchargeClampsCallCount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	for recorded, billed := range map[int]int{5: 5, 10_000: 10_000, 10_005: 10_000} {
		relayInfo := &relaycommon.RelayInfo{
			OriginModelName: "claude-3-7-sonnet",
			ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
				BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
					dto.BuildInToolWebSearch: {CallCount: recorded},
				},
			},
		}
		summary := &textQuotaSummary{ModelName: relayInfo.OriginModelName, GroupRatio: 1}

		surcharge := calculateTextToolCallSurcharge(ctx, relayInfo, summary)

		assert.Equal(t, []ToolSurchargeItem{{Name: dto.BuildInToolWebSearch, Count: billed, Price: 10}}, summary.ToolSurchargeItems, recorded)
		expected := decimal.NewFromFloat(10.0 * float64(billed) / 1000).Mul(decimal.NewFromFloat(common.QuotaPerUnit))
		assert.True(t, expected.Equal(surcharge), "recorded %d: got %s want %s", recorded, surcharge, expected)
	}
}

func TestMergeToolSurchargeItemsSaturatesCountOverflow(t *testing.T) {
	items := []ToolSurchargeItem{
		{Name: "custom_fn", Count: math.MaxInt, Price: 5},
		{Name: "custom_fn", Count: 1, Price: 5},
	}

	merged := mergeToolSurchargeItems(items)

	require.Len(t, merged, 1)
	assert.Equal(t, math.MaxInt, merged[0].Count)
}

// A zero-token request (e.g. /v1/alpha/search returns no usage) must still
// bill a tool-call surcharge. Regression for the TotalTokens==0 gate zeroing
// out the surcharge quota.
func TestCalculateTextQuotaSummaryZeroTokensStillBillsToolSurcharge(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "o1",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolWebSearchPreview: {CallCount: 1},
			},
		},
	}
	relayInfo.PriceData.GroupRatioInfo.GroupRatio = 1

	usage := &dto.Usage{} // zero tokens, mirrors alpha search
	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	require.Equal(t, 0, summary.TotalTokens)
	assert.False(t, summary.ToolCallSurchargeQuota.IsZero(), "surcharge should be computed")
	assert.Greater(t, summary.Quota, 0, "quota must not be zeroed out for a zero-token web search request")
	expected := common.QuotaFromDecimal(summary.ToolCallSurchargeQuota)
	assert.Equal(t, expected, summary.Quota)
}

func TestClaudeCacheOnlyUsageRemainsBillable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name      string
		usage     dto.ClaudeUsage
		wantQuota int
	}{
		{name: "one-hour cache write", usage: dto.ClaudeUsage{CacheCreationInputTokens: 20000, CacheCreation: &dto.ClaudeCacheCreationUsage{Ephemeral1hInputTokens: 20000}}, wantQuota: 100000},
		{name: "five-minute cache write", usage: dto.ClaudeUsage{CacheCreationInputTokens: 100, CacheCreation: &dto.ClaudeCacheCreationUsage{Ephemeral5mInputTokens: 100}}, wantQuota: 313},
		{name: "cache read", usage: dto.ClaudeUsage{CacheReadInputTokens: 100}, wantQuota: 25},
		{name: "no usage", usage: dto.ClaudeUsage{}, wantQuota: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			info := &relaycommon.RelayInfo{
				RelayFormat:     types.RelayFormatClaude,
				OriginModelName: "claude-opus-4-8",
				PriceData: hosttypes.PriceData{
					ModelRatio: 2.5, CompletionRatio: 5, CacheRatio: 0.1,
					CacheCreationRatio: 1.25, CacheCreation5mRatio: 1.25, CacheCreation1hRatio: 2,
					GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1},
				},
			}
			usage := &dto.Usage{UsageSemantic: dto.BillingUsageSemanticAnthropic, BillingUsage: dto.NewClaudeMessagesBillingUsage(&tc.usage)}
			summary := calculateTextQuotaSummary(ctx, info, effectiveBillingUsage(usage))
			assert.Zero(t, summary.PromptTokens)
			assert.Zero(t, summary.CompletionTokens)
			assert.Equal(t, tc.wantQuota, summary.Quota)
			assert.Equal(t, tc.wantQuota > 0, summary.hasBillableUsage())
			t.Logf("input=%d output=%d quota=%d", summary.PromptTokens, summary.CompletionTokens, summary.Quota)
		})
	}
}

func TestCalculateTextQuotaSummaryDoesNotApplyRequestMultipliersToToolSurcharge(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "o1",
		PriceData: hosttypes.PriceData{
			ModelRatio:      1,
			CompletionRatio: 1,
			GroupRatioInfo:  hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolWebSearchPreview: {CallCount: 1},
			},
		},
	}
	relayInfo.PriceData.AddOtherRatio("n", 3)

	summary := calculateTextQuotaSummary(ctx, relayInfo, &dto.Usage{})

	expected := decimal.NewFromFloat(10.0 / 1000).Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	assert.True(t, expected.Equal(summary.ToolCallSurchargeQuota))
	assert.Equal(t, common.QuotaFromDecimal(expected), summary.Quota)
}

func TestCalculateTextToolCallSurchargeGeminiGoogleSearch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "gemini-3.7-flash",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolGoogleSearch: {ToolName: dto.BuildInToolGoogleSearch, CallCount: 1},
			},
		},
	}
	summary := &textQuotaSummary{ModelName: "gemini-3.7-flash", GroupRatio: 1}

	surcharge := calculateTextToolCallSurcharge(ctx, relayInfo, summary)
	expected := decimal.NewFromFloat(14.0 / 1000).Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	assert.True(t, expected.Equal(surcharge), "got %s want %s", surcharge, expected)
	require.Len(t, summary.ToolSurchargeItems, 1)
	assert.Equal(t, dto.BuildInToolGoogleSearch, summary.ToolSurchargeItems[0].Name)
	assert.Equal(t, 1, summary.ToolSurchargeItems[0].Count)
	assert.Equal(t, 14.0, summary.ToolSurchargeItems[0].Price)
}

func TestCalculateTextToolCallSurchargeGeminiFunctionCall(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())

	operation_setting.SetToolPriceForTest("gemini_surcharge_fn", 5.0)
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest("gemini_surcharge_fn")
	})

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "gemini-2.5-flash",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				"gemini_surcharge_fn": {CallCount: 2},
			},
		},
	}
	summary := &textQuotaSummary{ModelName: "gemini-2.5-flash", GroupRatio: 1}

	surcharge := calculateTextToolCallSurcharge(ctx, relayInfo, summary)
	expected := decimal.NewFromFloat(5.0 * 2 / 1000).Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	assert.True(t, expected.Equal(surcharge), "got %s want %s", surcharge, expected)
	require.Len(t, summary.ToolSurchargeItems, 1)
	assert.Equal(t, "gemini_surcharge_fn", summary.ToolSurchargeItems[0].Name)
	assert.Equal(t, 2, summary.ToolSurchargeItems[0].Count)
	assert.Equal(t, 5.0, summary.ToolSurchargeItems[0].Price)

	other := model.NewLogOther()
	appendToolSurchargeLogInfo(other, summary.ToolSurchargeItems)
	assert.Equal(t, summary.ToolSurchargeItems, other.Snapshot()["tool_surcharges"])
}

func TestCalculateTextToolCallSurchargeImageGenerationDefaultPrice(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest(dto.BuildInToolImageGeneration)
	})

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "gpt-5.1",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolImageGeneration: {CallCount: 2},
			},
		},
	}
	summary := &textQuotaSummary{ModelName: "gpt-5.1", GroupRatio: 1.5}

	surcharge := calculateTextToolCallSurcharge(ctx, relayInfo, summary)
	expected := decimal.NewFromFloat(150.0).
		Mul(decimal.NewFromInt(2)).
		Div(decimal.NewFromInt(1000)).
		Mul(decimal.NewFromFloat(1.5)).
		Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	assert.True(t, expected.Equal(surcharge), "got %s want %s", surcharge, expected)
	require.Len(t, summary.ToolSurchargeItems, 1)
	assert.Equal(t, dto.BuildInToolImageGeneration, summary.ToolSurchargeItems[0].Name)
	assert.Equal(t, 2, summary.ToolSurchargeItems[0].Count)
	assert.Equal(t, 150.0, summary.ToolSurchargeItems[0].Price)
}

func TestCalculateTextToolCallSurchargeImageGenerationExplicitZeroDisables(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	operation_setting.SetToolPriceForTest(dto.BuildInToolImageGeneration, 0)
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest(dto.BuildInToolImageGeneration)
	})

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "gpt-5.1",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolImageGeneration: {CallCount: 3},
			},
		},
	}
	summary := &textQuotaSummary{ModelName: "gpt-5.1", GroupRatio: 1}

	surcharge := calculateTextToolCallSurcharge(ctx, relayInfo, summary)
	assert.True(t, surcharge.IsZero())
	assert.Empty(t, summary.ToolSurchargeItems)
}

func TestCalculateTextQuotaSummaryImageGenerationUsesStructuredSurcharge(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	t.Cleanup(func() {
		operation_setting.DeleteToolPriceForTest(dto.BuildInToolImageGeneration)
	})

	relayInfo := &relaycommon.RelayInfo{
		OriginModelName: "gpt-5.1",
		ResponsesUsageInfo: &relaycommon.ResponsesUsageInfo{
			BuiltInTools: map[string]*relaycommon.BuildInToolInfo{
				dto.BuildInToolImageGeneration: {CallCount: 1},
			},
		},
	}
	relayInfo.PriceData.GroupRatioInfo.GroupRatio = 1
	relayInfo.PriceData.ModelRatio = 1
	relayInfo.PriceData.CompletionRatio = 1

	usage := &dto.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}
	summary := calculateTextQuotaSummary(ctx, relayInfo, usage)

	require.Len(t, summary.ToolSurchargeItems, 1)
	assert.Equal(t, dto.BuildInToolImageGeneration, summary.ToolSurchargeItems[0].Name)
	assert.Equal(t, 1, summary.ToolSurchargeItems[0].Count)
	assert.Equal(t, 150.0, summary.ToolSurchargeItems[0].Price)

	expectedSurcharge := decimal.NewFromFloat(150.0 / 1000).Mul(decimal.NewFromFloat(common.QuotaPerUnit))
	assert.True(t, expectedSurcharge.Equal(summary.ToolCallSurchargeQuota),
		"got %s want %s", summary.ToolCallSurchargeQuota, expectedSurcharge)
	assert.Greater(t, summary.Quota, 0)
}

func TestAppendToolSurchargeLogInfoWritesOnlyStructuredFields(t *testing.T) {
	items := []ToolSurchargeItem{
		{Name: dto.BuildInToolWebSearch, Count: 2, Price: 10},
		{Name: dto.BuildInToolImageGeneration, Count: 1, Price: 150},
	}
	other := model.NewLogOther()

	appendToolSurchargeLogInfo(other, items)

	fields := other.Snapshot()
	assert.Equal(t, items, fields["tool_surcharges"])
	assert.NotContains(t, fields, "web_search")
	assert.NotContains(t, fields, "web_search_call_count")
	assert.NotContains(t, fields, "web_search_price")
	assert.NotContains(t, fields, "file_search")
	assert.NotContains(t, fields, "image_generation_call")
	assert.NotContains(t, fields, "image_generation_call_price")
}

func TestChannelPricingSettlesAllTokenLanesTogether(t *testing.T) {
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	info := &relaycommon.RelayInfo{
		OriginModelName: "channel-multimodal",
		StartTime:       time.Now(),
		PriceData: hosttypes.PriceData{
			ChannelPricing: true, AudioPricingEnabled: true,
			ModelRatio: 2, CompletionRatio: 4, CacheRatio: 0.1,
			CacheCreationRatio: 1.25, CacheCreation5mRatio: 1.25, CacheCreation1hRatio: 2,
			ImageRatio: 2, AudioRatio: 3, AudioCompletionRatio: 5,
			GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1},
		},
	}
	usage := &dto.Usage{
		PromptTokens: 1000, CompletionTokens: 200,
		PromptTokensDetails:    dto.InputTokenDetails{CachedTokens: 100, CachedCreationTokens: 50, ImageTokens: 60, AudioTokens: 40},
		CompletionTokenDetails: dto.OutputTokenDetails{AudioTokens: 30},
	}
	// (750 text + 100*.1 cache + 50*1.25 write + 60*2 image +
	// 40*3 audio + 170*4 completion + 30*3*5 audio output) * 2.
	assert.Equal(t, 4385, calculateTextQuotaSummary(ctx, info, usage).Quota)
	assert.Nil(t, info.QuotaClamp)

	usage.UsageSemantic = "anthropic"
	usage.PromptTokens = 850 // Claude input already excludes read/write cache.
	usage.ClaudeCacheCreation5mTokens = 10
	usage.ClaudeCacheCreation1hTokens = 20
	// Cache write becomes 20*1.25 + 10*1.25 + 20*2 = 77.5.
	assert.Equal(t, 4415, calculateTextQuotaSummary(ctx, info, usage).Quota)
	assert.Nil(t, info.QuotaClamp)
}

func TestChannelPricingZeroLanesStayFree(t *testing.T) {
	for _, test := range []struct {
		name  string
		usage dto.Usage
	}{
		{"cache", dto.Usage{PromptTokens: 1000, PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 1000}}},
		{"cache write", dto.Usage{PromptTokens: 1000, PromptTokensDetails: dto.InputTokenDetails{CachedCreationTokens: 1000}}},
		{"image", dto.Usage{PromptTokens: 1000, PromptTokensDetails: dto.InputTokenDetails{ImageTokens: 1000}}},
		{"audio", dto.Usage{PromptTokens: 1000, CompletionTokens: 200, PromptTokensDetails: dto.InputTokenDetails{AudioTokens: 1000}, CompletionTokenDetails: dto.OutputTokenDetails{AudioTokens: 200}}},
		{"output", dto.Usage{CompletionTokens: 200}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			info := &relaycommon.RelayInfo{
				OriginModelName: "gemini-2.5-flash", StartTime: time.Now(),
				PriceData: hosttypes.PriceData{ChannelPricing: true, AudioPricingEnabled: true, ModelRatio: 2, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
			}
			assert.Zero(t, calculateTextQuotaSummary(ctx, info, &test.usage).Quota, "explicit zero must not become a one-quota minimum or a global Gemini audio price")
		})
	}
	quota, clamp, _ := calculateAudioQuota(QuotaInfo{ChannelPricing: true, ModelRatio: 2, GroupRatio: 1, InputDetails: TokenDetails{AudioTokens: 1000}})
	assert.Zero(t, quota)
	assert.Nil(t, clamp)
}

func TestPrepareChannelBillingCreatesAndRefundsReservationAfterFreeAttempt(t *testing.T) {
	truncate(t)
	const userID = 741
	seedUser(t, userID, 500000)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	info := &relaycommon.RelayInfo{
		UserId: userID, OriginModelName: "channel-fixed-price", IsPlayground: true, ForcePreConsume: true,
		UserSetting: dto.UserSetting{BillingPreference: "wallet_only"},
		PriceData:   hosttypes.PriceData{FreeModel: true, UsePrice: true},
	}
	require.Nil(t, PrepareBillingForSelectedChannel(ctx, info))
	require.Nil(t, info.Billing)

	// The effective pricing resolver selects a paid retry after a free one.
	info.PriceData.FreeModel = false
	info.PriceData.QuotaToPreConsume = 100000
	require.Nil(t, PrepareBillingForSelectedChannel(ctx, info))
	require.NotNil(t, info.Billing)
	assert.Equal(t, 100000, info.FinalPreConsumedQuota)
	quota, err := model.GetUserQuota(userID, false)
	require.NoError(t, err)
	assert.Equal(t, 400000, quota)

	info.PriceData.FreeModel = true
	info.PriceData.QuotaToPreConsume = 0
	require.Nil(t, PrepareBillingForSelectedChannel(ctx, info))
	assert.Equal(t, 100000, info.FinalPreConsumedQuota, "a cheaper retry releases funds only at settlement")
	assert.False(t, info.PriceData.FreeModel, "an existing session must still settle/refund")
	require.NoError(t, SettleBilling(ctx, info, 0))
	quota, err = model.GetUserQuota(userID, false)
	require.NoError(t, err)
	assert.Equal(t, 500000, quota)
}

func TestChannelRealtimeExpressionUsesAudioAndCacheTokens(t *testing.T) {
	truncate(t)
	const userID = 742
	seedUser(t, userID, 500000)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("POST", "/v1/realtime", nil)
	const expr = `tier("audio", p * 2 + c * 4 + ai * 6 + ao * 10 + cr)`
	info := &relaycommon.RelayInfo{
		UserId: userID, OriginModelName: "channel-realtime", IsPlayground: true, ForcePreConsume: true,
		UserSetting: dto.UserSetting{BillingPreference: "wallet_only"},
		ChannelMeta: &relaycommon.ChannelMeta{}, StartTime: time.Now(),
		PriceData:             hosttypes.PriceData{ChannelPricing: true, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
		TieredBillingSnapshot: &billingexpr.BillingSnapshot{BillingMode: "tiered_expr", ExprString: expr, GroupRatio: 1, QuotaPerUnit: common.QuotaPerUnit},
	}
	require.Nil(t, PreConsumeBilling(ctx, 5000, info))
	PostWssConsumeQuota(ctx, info, info.OriginModelName, &dto.RealtimeUsage{
		InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500,
		InputTokenDetails:  dto.InputTokenDetails{AudioTokens: 100, CachedTokens: 200, TextTokens: 900},
		OutputTokenDetails: dto.OutputTokenDetails{AudioTokens: 50, TextTokens: 450},
	}, nil)
	quota, err := model.GetUserQuota(userID, false)
	require.NoError(t, err)
	// (700*2 + 450*4 + 100*6 + 50*10 + 200) * .5 = 2250.
	assert.Equal(t, 497750, quota)
}

func TestChannelFixedPriceAudioAndRealtimeSettlement(t *testing.T) {
	for _, realtime := range []bool{false, true} {
		name := "audio"
		if realtime {
			name = "realtime"
		}
		t.Run(name, func(t *testing.T) {
			truncate(t)
			const userID = 743
			seedUser(t, userID, 500000)
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Request = httptest.NewRequest("POST", "/v1/audio/speech", nil)
			info := &relaycommon.RelayInfo{
				UserId: userID, OriginModelName: "channel-audio", IsPlayground: true, ForcePreConsume: true, UsePrice: true,
				UserSetting: dto.UserSetting{BillingPreference: "wallet_only"},
				ChannelMeta: &relaycommon.ChannelMeta{}, StartTime: time.Now(),
				PriceData: hosttypes.PriceData{ChannelPricing: true, UsePrice: true, ModelPrice: 0.1, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
			}
			require.Nil(t, PreConsumeBilling(ctx, 50000, info))
			input := dto.InputTokenDetails{AudioTokens: 1000}
			output := dto.OutputTokenDetails{AudioTokens: 500}
			if realtime {
				PostWssConsumeQuota(ctx, info, info.OriginModelName, &dto.RealtimeUsage{InputTokens: 1000, OutputTokens: 500, TotalTokens: 1500, InputTokenDetails: input, OutputTokenDetails: output}, nil)
			} else {
				PostAudioConsumeQuota(ctx, info, &dto.Usage{PromptTokens: 1000, CompletionTokens: 500, TotalTokens: 1500, PromptTokensDetails: input, CompletionTokenDetails: output}, nil)
			}
			quota, err := model.GetUserQuota(userID, false)
			require.NoError(t, err)
			assert.Equal(t, 450000, quota, "nonempty audio usage settles the configured $0.1 fixed price")
		})
	}
}

func TestChannelCachedAudioAndImagesArePricedOnce(t *testing.T) {
	for _, test := range []struct {
		name                         string
		prompt, cached, audio, image int
		details                      *dto.CachedTokenDetails
		want                         int
	}{
		{"fully cached audio without breakdown", 2000, 2000, 2000, 0, nil, 200},
		{"fully cached audio with breakdown", 2000, 2000, 2000, 0, &dto.CachedTokenDetails{AudioTokens: common.GetPointer(2000)}, 200},
		{"partial known audio", 2000, 1000, 1000, 0, &dto.CachedTokenDetails{AudioTokens: common.GetPointer(600), TextTokens: common.GetPointer(400)}, 3900},
		{"partial known audio and image", 2000, 1000, 1000, 40, &dto.CachedTokenDetails{AudioTokens: common.GetPointer(600), ImageTokens: common.GetPointer(20), TextTokens: common.GetPointer(380)}, 3980},
		{"unknown overlap stays within uncached budget", 2000, 1000, 1500, 0, nil, 8100},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			info := &relaycommon.RelayInfo{OriginModelName: "cache-audio", StartTime: time.Now(), PriceData: hosttypes.PriceData{
				ChannelPricing: true, AudioPricingEnabled: true, ModelRatio: 1, CacheRatio: .1, AudioRatio: 8, ImageRatio: 5, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1},
			}}
			usage := &dto.Usage{PromptTokens: test.prompt, PromptTokensDetails: dto.InputTokenDetails{CachedTokens: test.cached, AudioTokens: test.audio, ImageTokens: test.image, CachedTokensDetails: test.details}}
			assert.Equal(t, test.want, calculateTextQuotaSummary(ctx, info, usage).Quota)
			params := BuildTieredTokenParams(usage, false, map[string]bool{"cr": true, "ai": true, "img": true})
			assert.InDelta(t, float64(test.want), params.P+params.CR*.1+params.AI*8+params.Img*5, .00001)
			assert.LessOrEqual(t, params.P+params.CR+params.AI+params.Img, float64(test.prompt))
			withoutCacheLane := BuildTieredTokenParams(usage, false, map[string]bool{"ai": true})
			assert.Equal(t, float64(test.audio), withoutCacheLane.AI, "an expression that does not price cache retains the full audio input")
		})
	}
}

// A request whose upstream returns no usage is logged without a charge. The
// reason is stored as content_parts, which the web console renders in the
// viewer's language; content keeps the English text.
func TestPostTextConsumeQuotaLogsMissingUsageAsStructuredContent(t *testing.T) {
	truncate(t)
	const userID, channelID = 62, 62
	seedUser(t, userID, 10_000)
	seedChannel(t, channelID)
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
	info := &relaycommon.RelayInfo{
		UserId:          userID,
		OriginModelName: "missing-usage-model",
		UsingGroup:      "default",
		StartTime:       time.Now(),
		ChannelMeta:     &relaycommon.ChannelMeta{ChannelId: channelID},
		PriceData:       hosttypes.PriceData{ModelRatio: 1, CompletionRatio: 1, GroupRatioInfo: hosttypes.GroupRatioInfo{GroupRatio: 1}},
	}

	PostTextConsumeQuota(ctx, info, &dto.Usage{}, nil)

	log := getLastLog(t)
	require.NotNil(t, log)
	assert.Zero(t, log.Quota)
	assert.Equal(t, "Upstream returned no usage, so nothing was charged (possibly an upstream timeout)", log.Content)
	var other map[string]any
	require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
	assert.Equal(t, []any{
		map[string]any{"key": "Upstream returned no usage, so nothing was charged (possibly an upstream timeout)"},
	}, other["content_parts"])
}
