package controller

import (
	"context"
	"errors"
	"fmt"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShouldRetryHonorsPinRetryMode(t *testing.T) {
	openaiErr := types.NewOpenAIError(errors.New("upstream"), types.ErrorCodeBadResponseStatusCode, http.StatusInternalServerError)

	c := newPinRetryContext()
	assert.True(t, service.ShouldRetryRelayError(c, openaiErr, 1))

	origin := newPinRetryContext()
	service.GetChannelConstraints(origin).AddPin(dto.ChannelPin{
		ChannelId: 2,
		Source:    dto.PinSourceOriginTask,
		Rank:      dto.PinRankOriginTask,
		RetryMode: dto.PinRetrySameChannel,
	})
	assert.True(t, service.ShouldRetryRelayError(origin, openaiErr, 1), "origin pin retries on the same channel")

	token := newPinRetryContext()
	service.GetChannelConstraints(token).AddPin(dto.ChannelPin{
		ChannelId: 1,
		Source:    dto.PinSourceToken,
		Rank:      dto.PinRankToken,
		RetryMode: dto.PinRetrySingleAttempt,
	})
	assert.Equal(t, service.PolicyDecision{Action: "stop", Reason: "pinned_channel", Source: "channel_constraint"}, service.DecideRelayRetry(token, openaiErr, 1), "token pin suppresses retry")
}

func TestShouldRetryTaskRelayHonorsPinRetryMode(t *testing.T) {
	taskErr := &dto.TaskError{StatusCode: http.StatusInternalServerError}

	c := newPinRetryContext()
	assert.Equal(t, "retry", decideTaskRetry(c, taskErr, 1).Action)

	origin := newPinRetryContext()
	service.GetChannelConstraints(origin).AddPin(dto.ChannelPin{
		ChannelId: 2,
		Source:    dto.PinSourceOriginTask,
		Rank:      dto.PinRankOriginTask,
		RetryMode: dto.PinRetrySameChannel,
	})
	assert.Equal(t, "retry", decideTaskRetry(origin, taskErr, 1).Action)

	token := newPinRetryContext()
	service.GetChannelConstraints(token).AddPin(dto.ChannelPin{
		ChannelId: 1,
		Source:    dto.PinSourceToken,
		Rank:      dto.PinRankToken,
		RetryMode: dto.PinRetrySingleAttempt,
	})
	assert.Equal(t, service.PolicyDecision{Action: "stop", Reason: "pinned_channel", Source: "channel_constraint"}, decideTaskRetry(token, taskErr, 1))
}

func TestSameChannelPinsMergeToStricterRetryMode(t *testing.T) {
	c := newPinRetryContext()
	constraints := service.GetChannelConstraints(c)
	constraints.AddPin(dto.ChannelPin{
		ChannelId: 7,
		Source:    dto.PinSourceOriginTask,
		Rank:      dto.PinRankOriginTask,
		RetryMode: dto.PinRetrySameChannel,
	})
	constraints.AddPin(dto.ChannelPin{
		ChannelId: 7,
		Source:    dto.PinSourceToken,
		Rank:      dto.PinRankToken,
		RetryMode: dto.PinRetrySingleAttempt,
	})
	pin, found, overridden := constraints.ResolvedPin()
	require.True(t, found)
	assert.Equal(t, 7, pin.ChannelId)
	assert.Equal(t, dto.PinRetrySingleAttempt, pin.RetryMode)
	assert.Empty(t, overridden)
	assert.False(t, service.ShouldRetryRelayError(c, types.NewOpenAIError(errors.New("upstream"), types.ErrorCodeBadResponseStatusCode, http.StatusInternalServerError), 1))
}

func newPinRetryContext() *gin.Context {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	return c
}

func TestDeterministicRequestErrorsDoNotRetryOrDisableCredentials(t *testing.T) {
	previousRules := operation_setting.ErrorRecognitionRulesJSONString()
	previousDisable := common.AutomaticDisableChannelEnabled
	previousRetry := operation_setting.AutomaticRetryStatusCodeRanges
	previousDisableRanges := operation_setting.AutomaticDisableStatusCodeRanges
	t.Cleanup(func() {
		require.NoError(t, operation_setting.LoadErrorRecognitionRulesJSON(previousRules))
		common.AutomaticDisableChannelEnabled = previousDisable
		operation_setting.AutomaticRetryStatusCodeRanges = previousRetry
		operation_setting.AutomaticDisableStatusCodeRanges = previousDisableRanges
	})
	// Display configuration and broad status ranges must not re-enable invalid
	// bodies, quarantine a healthy key, or move the request to another mirror.
	require.NoError(t, operation_setting.LoadErrorRecognitionRulesJSON(`[]`))
	common.AutomaticDisableChannelEnabled = true
	operation_setting.AutomaticRetryStatusCodeRanges = []operation_setting.StatusCodeRange{{Start: 400, End: 599}}
	operation_setting.AutomaticDisableStatusCodeRanges = []operation_setting.StatusCodeRange{{Start: 400, End: 599}}
	for _, tc := range []struct {
		name, message string
		status        int
		stop          bool
	}{
		{"reported JSON variant", "Failed to deserialize the JSON body into the target type: messages[3]: unknown variant `reasoning`, expected one of `text`, `image_url`, `file`", 422, true},
		{"missing file source", "file must have a file_id or file_data", 400, true},
		{"unprocessable body omitted", "bad response status code 422", 422, true},
		{"oversized request", "request too large", 413, true},
		{"unsupported media", "unsupported content type", 415, true},
		{"context wrapped in gateway error", "This model's maximum context length is 1048576 tokens. However, you requested 1770481 tokens", 502, true},
		{"invalid tool schema", "invalid schema for function search", 500, true},
		{"missing tool result", "tool_use ids were found without tool_result blocks immediately after", 400, true},
		{"orphan tool message", "Messages with role 'tool' must be a response to a preceding message with 'tool_calls'", 500, true},
		{"disabled mandatory thinking", "该模型始终思考，不支持关闭思考；请使用 low、high 或 max。", 500, true},
		{"invalid content type", "messages.content.type 参数非法，取值范围 ['text']", 500, true},
		{"invalid base64", ".messages[1].content[0]: Invalid base64 data", 500, true},
		{"empty tool name", "Invalid 'tools[0].function.name': empty string", 500, true},
		{"invalid output schema", "response_format json_schema is not supported", 503, true},
		{"transient overload", "service unavailable", 503, false},
		{"rate limit", "too many requests", 429, false},
		{"invalid credential", "invalid_api_key", 401, false},
		{"upstream balance", "insufficient account balance", 402, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := newPinRetryContext()
			apiErr := types.NewOpenAIError(errors.New(tc.message), types.ErrorCodeBadResponseStatusCode, tc.status)
			want := "retry"
			if tc.stop {
				want = "stop"
			}
			assert.Equal(t, want, service.DecideRelayRetry(ctx, apiErr, 3).Action)
			assert.Equal(t, want, decideTaskRetry(ctx, &dto.TaskError{StatusCode: tc.status, Message: tc.message}, 3).Action)
			if tc.stop {
				assert.Equal(t, "non_retryable_error", service.DecideRelayRetry(ctx, apiErr, 3).Reason)
				assert.False(t, service.ShouldDisableChannel(apiErr))
				failed, retry := service.FailChannelEndpoint(ctx, nil, apiErr)
				assert.False(t, failed)
				assert.False(t, retry)
			}
		})
	}
}

func TestRelayErrorCategoryHealthAndLogProjection(t *testing.T) {
	previous := operation_setting.ErrorRecognitionRulesJSONString()
	t.Cleanup(func() { require.NoError(t, operation_setting.LoadErrorRecognitionRulesJSON(previous)) })
	// Custom short labels cannot change health accounting or retry decisions.
	require.NoError(t, operation_setting.LoadErrorRecognitionRulesJSON(`[{"name":"custom","label":"Custom label","enabled":true,"match":"regex","pattern":".*"}]`))
	for _, tc := range []struct {
		name     string
		err      *types.NewAPIError
		category string
		outcome  perfmetrics.Outcome
	}{
		{"file validation", types.NewErrorWithStatusCode(errors.New("file must have a file_id or file_data"), types.ErrorCodeConvertRequestFailed, 400), "parameter", perfmetrics.OutcomeIgnored},
		{"upstream reasoning variant", types.NewOpenAIError(errors.New("Failed to deserialize the JSON body into the target type: messages[3]: unknown variant `reasoning`"), types.ErrorCodeBadResponseStatusCode, 422), "parameter", perfmetrics.OutcomeIgnored},
		{"thinking validation", types.NewErrorWithStatusCode(errors.New("该模型始终思考，不支持关闭思考；请使用 low、high 或 max。"), types.ErrorCodeConvertRequestFailed, 400), "parameter", perfmetrics.OutcomeIgnored},
		{"thinking wrapped upstream", types.NewOpenAIError(errors.New("该模型始终思考，不支持关闭思考；请使用 low、high 或 max。"), types.ErrorCodeBadResponseStatusCode, 500), "parameter", perfmetrics.OutcomeIgnored},
		{"real local conversion failure", types.NewErrorWithStatusCode(errors.New("not implemented"), types.ErrorCodeConvertRequestFailed, 400), "service", perfmetrics.OutcomeFailure},
		{"real OpenAI wrapped conversion failure", types.NewOpenAIError(errors.New("not implemented"), types.ErrorCodeConvertRequestFailed, 422), "service", perfmetrics.OutcomeFailure},
		{"tokenizer failure", types.NewErrorWithStatusCode(errors.New("encoder unavailable"), types.ErrorCodeCountTokenFailed, 400), "service", perfmetrics.OutcomeFailure},
		{"credential before broad type", types.WithOpenAIError(types.OpenAIError{Message: "invalid_api_key", Code: "invalid_api_key", Type: "invalid_request_error"}, 400), "service", perfmetrics.OutcomeFailure},
		{"cancel 499", types.NewOpenAIError(context.Canceled, types.ErrorCodeReadResponseBodyFailed, 499), "canceled", perfmetrics.OutcomeIgnored},
		{"upstream deadline", types.NewOpenAIError(context.DeadlineExceeded, types.ErrorCodeReadResponseBodyFailed, 504), "service", perfmetrics.OutcomeFailure},
		{"unrelated upstream failure", types.NewOpenAIError(errors.New("internal server error"), types.ErrorCodeBadResponseStatusCode, 500), "service", perfmetrics.OutcomeFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := newPinRetryContext()
			if tc.category == "canceled" {
				requestContext, cancel := context.WithCancel(ctx.Request.Context())
				cancel()
				ctx.Request = ctx.Request.WithContext(requestContext)
				require.True(t, service.NormalizeClientCanceledRelayError(requestContext, tc.err))
			}
			info := &relaycommon.RelayInfo{}
			assert.Equal(t, tc.outcome, perfmetrics.ClassifyRelayOutcome(ctx.Request.Context(), info, tc.err))
			if tc.outcome == perfmetrics.OutcomeIgnored {
				assert.Nil(t, perfmetrics.RelayObservation(ctx.Request.Context(), info, tc.err))
			} else {
				observation := perfmetrics.RelayObservation(ctx.Request.Context(), info, tc.err)
				require.NotNil(t, observation)
				assert.False(t, *observation)
			}
			assert.Equal(t, tc.category == "parameter", service.IsRequestParameterError(tc.err))
			if tc.category == "parameter" || tc.category == "canceled" {
				assert.Equal(t, "stop", service.DecideRelayRetry(ctx, tc.err, 3).Action)
			}
			metadata, err := common.Marshal(map[string]any{"status_code": tc.err.StatusCode, "error_code": tc.err.GetErrorCode(), "error_type": tc.err.GetErrorType()})
			require.NoError(t, err)
			summary := operation_setting.ClassifyRequestError(tc.err.ErrorWithStatusCode(), string(metadata))
			assert.Equal(t, tc.category, summary.Category)
			assert.Equal(t, "Custom label", summary.Label)
		})
	}
	for _, tc := range []struct{ name, metadata, category string }{
		{"paid client cancellation", `{"stream_status":{"status":"error","response_status":"cancelled","end_reason":"client_gone","end_error":"client connection closed"}}`, "canceled"},
		{"upstream failure before close", `{"status_code":500,"stream_status":{"response_status":"failed","end_reason":"client_gone","end_error":"internal server error"}}`, "service"},
		{"deadline is not cancellation", `{"stream_status":{"end_reason":"client_gone","end_error":"context deadline exceeded"}}`, "service"},
		{"408 is not cancellation", `{"status_code":408,"stream_status":{"response_status":"cancelled"}}`, "service"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.category, operation_setting.ClassifyRequestError("", tc.metadata).Category)
		})
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	assert.Equal(t, perfmetrics.OutcomeFailure, perfmetrics.ClassifyRelayOutcome(canceled, &relaycommon.RelayInfo{}, types.InitOpenAIError("server_error", 500)))
	assert.Equal(t, perfmetrics.OutcomeIgnored, perfmetrics.ClassifyRelayOutcome(t.Context(), &relaycommon.RelayInfo{}, types.InitOpenAIError("unknown", 400)), "retain legacy unknown upstream 400 accounting")
}

func TestRequestPolicyConfigReturnsSettingsWithoutMigration(t *testing.T) {
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	GetRequestPolicy(ctx)
	assert.Equal(t, http.StatusOK, recorder.Code)
	var response struct {
		Success bool           `json:"success"`
		Data    map[string]any `json:"data"`
	}
	require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
	assert.True(t, response.Success)
	assert.Contains(t, response.Data, "options")
	assert.NotContains(t, response.Data, "migration")
	assert.NotContains(t, response.Data, "differences")
}

func TestChannelAffinityRetryPriorities(t *testing.T) {
	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			dsn := ""
			if dialect.env != "" {
				dsn = os.Getenv(dialect.env)
				if dsn == "" {
					t.Skipf("%s not configured", dialect.env)
				}
			}
			db := modelManagementDB(t, dialect.kind, dsn)
			previousRetryTimes := common.RetryTimes
			previousGroups := setting.UserUsableGroups2JSONString()
			previousMaxGroups := setting.GetMaxTokenAutoGroups()
			affinity := operation_setting.GetChannelAffinitySetting()
			previousAffinity := *affinity
			t.Cleanup(func() {
				common.RetryTimes = previousRetryTimes
				*affinity = previousAffinity
				require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(previousGroups))
				require.NoError(t, setting.UpdateMaxTokenAutoGroups(fmt.Sprint(previousMaxGroups)))
			})
			require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default","vip":"VIP","empty":"Empty"}`))
			require.NoError(t, setting.UpdateMaxTokenAutoGroups("2"))
			require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1,"vip":1,"empty":1}`))
			const modelName = "affinity-retry-test"
			for _, spec := range []struct {
				id       int
				priority int64
				group    string
			}{{24, 4, "default"}, {27, 3, "default"}, {30, 2, "default"}, {34, 4, "vip"}, {37, 3, "vip"}} {
				channel := model.Channel{
					Id: spec.id, Name: fmt.Sprintf("channel-%d", spec.id), Type: constant.ChannelTypeOpenAI,
					Key: "test-only", Status: common.ChannelStatusEnabled, Models: modelName, Group: spec.group,
					Priority: common.GetPointer(spec.priority), Weight: common.GetPointer(uint(1)),
				}
				require.NoError(t, db.Create(&channel).Error)
				require.NoError(t, channel.AddAbilities(db))
			}
			for _, cached := range []bool{false, true} {
				common.MemoryCacheEnabled = cached
				model.InitChannelCache()
				for _, tc := range []struct {
					name, mode string
					binding    int
					retries    int
					autoGroups []string
					crossGroup bool
					want       []int
				}{
					{name: "ordinary routing", mode: "off", retries: 2, want: []int{24, 27, 30}},
					{name: "affinity miss", mode: "prefer", retries: 2, want: []int{24, 27, 30}},
					{name: "affinity hit", mode: "prefer", binding: 27, retries: 2, want: []int{27, 24, 27}},
					{name: "no retry budget", mode: "prefer", binding: 27, want: []int{27}},
					{name: "one retry", mode: "prefer", binding: 27, retries: 1, want: []int{27, 24}},
					{name: "strict session", mode: "strict", binding: 27, retries: 2, want: []int{27}},
					{name: "auto group", mode: "prefer", binding: 27, retries: 1, autoGroups: []string{"default", "vip"}, want: []int{27, 24}},
					{name: "cross group", mode: "prefer", binding: 27, retries: 1, autoGroups: []string{"default", "vip"}, crossGroup: true, want: []int{27, 24, 34, 37}},
					{name: "skip empty group", mode: "prefer", binding: 27, retries: 1, autoGroups: []string{"empty", "default"}, want: []int{27, 24, 27}},
				} {
					t.Run(fmt.Sprintf("cache=%t/%s", cached, tc.name), func(t *testing.T) {
						common.RetryTimes = tc.retries
						*affinity = operation_setting.ChannelAffinitySetting{
							Enabled: true, DefaultTTLSeconds: 60, MaxEntries: 100,
							Rules: []operation_setting.ChannelAffinityRule{{
								Name: t.Name(), ModelRegex: []string{"^" + modelName + "$"}, SessionMode: tc.mode,
								KeySources: []operation_setting.ChannelAffinityKeySource{{Type: "request_header", Key: "X-Session"}},
							}},
						}
						ctx := newPinRetryContext()
						ctx.Request.Header.Set("X-Session", t.Name())
						group := "default"
						common.SetContextKey(ctx, constant.ContextKeyUserGroup, "default")
						if tc.autoGroups != nil {
							group = "auto"
							common.SetContextKey(ctx, constant.ContextKeyTokenAutoGroups, tc.autoGroups)
							common.SetContextKey(ctx, constant.ContextKeyTokenCrossGroupRetry, tc.crossGroup)
						}
						if tc.binding != 0 {
							_, found := service.GetPreferredChannelByAffinity(ctx, modelName, group)
							require.False(t, found)
							service.RecordChannelAffinity(ctx, tc.binding)
							t.Cleanup(func() { service.ClearCurrentChannelAffinityCache(ctx) })
						}
						// HTTP distribution and the relay loop use separate RetryParam values.
						channel, _, selectionErr := service.SelectChannelForRequest(ctx, modelName, &service.RetryParam{Ctx: ctx, TokenGroup: group, ModelName: modelName})
						require.Nil(t, selectionErr)
						require.NotNil(t, channel)
						retry := &service.RetryParam{Ctx: ctx, TokenGroup: group, ModelName: modelName}
						upstreamErr := types.NewOpenAIError(errors.New("upstream failure"), types.ErrorCodeBadResponseStatusCode, http.StatusInternalServerError)
						var attempts []int
						for ; retry.GetRetry() <= common.RetryTimes; retry.IncreaseRetry() {
							if len(attempts) > 0 {
								var err error
								channel, _, err = service.CacheGetRandomSatisfiedChannel(retry)
								require.NoError(t, err)
								if channel == nil {
									break
								}
							}
							service.AppendUsedChannel(ctx, channel.Id)
							attempts = append(attempts, channel.Id)
							require.LessOrEqual(t, len(attempts), len(tc.want), "retry budget must not increase")
							if service.DecideRelayRetry(ctx, upstreamErr, common.RetryTimes-retry.GetRetry()).Action != "retry" {
								break
							}
						}
						assert.Equal(t, tc.want, attempts)
					})
				}
			}
		})
	}
}

func TestRequestPolicyRoutingDatabaseMatrix(t *testing.T) {
	require.NoError(t, i18n.Init())
	for _, dialect := range []struct{ kind, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.kind, func(t *testing.T) {
			dsn := ""
			if dialect.env != "" {
				dsn = os.Getenv(dialect.env)
				if dsn == "" {
					t.Skipf("%s not configured", dialect.env)
				}
			}
			db := modelManagementDB(t, dialect.kind, dsn)
			previousGroups := setting.UserUsableGroups2JSONString()
			previousRatios, err := common.Marshal(ratio_setting.GetGroupRatioCopy())
			require.NoError(t, err)
			require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(`{"default":"Default"}`))
			require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(`{"default":1}`))
			t.Cleanup(func() {
				require.NoError(t, setting.UpdateUserUsableGroupsByJSONString(previousGroups))
				require.NoError(t, ratio_setting.UpdateGroupRatioByJSONString(string(previousRatios)))
			})
			// Channel 1 holds the session binding but is no longer usable.
			channels := []model.Channel{
				{Id: 1, Name: "A", Type: 1, Key: "test-only", Status: common.ChannelStatusAutoDisabled, Models: "policy-test", Group: "default", Priority: common.GetPointer(int64(10))},
				{Id: 2, Name: "B", Type: 1, Key: "test-only", Status: common.ChannelStatusEnabled, Models: "policy-test", Group: "default", Priority: common.GetPointer(int64(5))},
			}
			for i := range channels {
				require.NoError(t, db.Create(&channels[i]).Error)
				require.NoError(t, channels[i].AddAbilities(db))
			}
			affinity := operation_setting.GetChannelAffinitySetting()
			previousAffinity := *affinity
			t.Cleanup(func() { *affinity = previousAffinity })
			for _, cached := range []bool{false, true} {
				for _, keep := range []bool{false, true} {
					for _, tc := range []struct {
						globalMode, ruleMode string
						blocked              bool
					}{
						{"strict", "inherit", true},
						{"prefer", "strict", true},
						{"prefer", "inherit", false},
						{"strict", "prefer", false},
					} {
						t.Run(fmt.Sprintf("cache=%t/keep=%t/global=%s/rule=%s", cached, keep, tc.globalMode, tc.ruleMode), func(t *testing.T) {
							common.MemoryCacheEnabled = cached
							model.InitChannelCache()
							snapshot, err := model.BuildRequestPolicy(map[string]string{
								"channel_affinity_setting.enabled":                  "true",
								"channel_affinity_setting.session_mode":             tc.globalMode,
								"channel_affinity_setting.keep_on_channel_disabled": fmt.Sprint(keep),
								"channel_affinity_setting.rules":                    fmt.Sprintf(`[{"name":"session","model_regex":[".*"],"key_sources":[{"type":"request_header","key":"X-Session"}],"session_mode":%q}]`, tc.ruleMode),
							})
							require.NoError(t, err)
							*affinity = snapshot.Affinity
							seed := newPinRetryContext()
							seed.Request.Header.Set("X-Session", t.Name())
							_, found := service.GetPreferredChannelByAffinity(seed, "policy-test", "default")
							require.False(t, found)
							seed.Set("channel_id", 1)
							service.RecordChannelAffinity(seed, 1)
							t.Cleanup(func() { service.ClearCurrentChannelAffinityCache(seed) })
							bound, found := service.GetPreferredChannelByAffinity(seed, "policy-test", "default")
							require.True(t, found)
							require.Equal(t, 1, bound)

							request := newPinRetryContext()
							request.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"policy-test"}`))
							request.Request.Header.Set("Content-Type", "application/json")
							request.Request.Header.Set("X-Session", t.Name())
							common.SetContextKey(request, constant.ContextKeyUsingGroup, "default")
							middleware.Distribute()(request)
							events := service.RequestPolicy(request).Events()
							assert.True(t, slices.ContainsFunc(events, func(event service.PolicyEvent) bool { return event.Decision.Reason == "session_rule_matched" }), "decision events are recorded for every request")
							bound, found = service.GetPreferredChannelByAffinity(seed, "policy-test", "default")
							if tc.blocked {
								assert.Equal(t, http.StatusServiceUnavailable, request.Writer.Status())
								assert.True(t, request.IsAborted())
								assert.Equal(t, keep, found, "binding retention is independent of strict request handling")
								if found {
									assert.Equal(t, 1, bound)
								}
								return
							}
							assert.False(t, request.IsAborted())
							assert.Equal(t, 2, common.GetContextKeyInt(request, constant.ContextKeyChannelId), "prefer falls back to the next eligible channel")
							require.True(t, found)
							assert.Equal(t, 2, bound, "a successful fallback rebinds the session")
						})
					}
				}
			}
		})
	}
}
