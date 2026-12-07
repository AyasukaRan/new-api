package openai

import (
	"testing"

	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDeepSeekStreamCancellationUsage(t *testing.T) {
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
	for _, tc := range []struct {
		name, prefix, last      string
		channel, prompt, output int
		estimated               bool
	}{
		{name: "received output only", channel: constant.ChannelTypeDeepSeek, last: `{"choices":[{"index":0,"delta":{}}]}`, output: 1, estimated: true},
		{name: "provider usage wins", channel: constant.ChannelTypeDeepSeek, last: `{"choices":[{"index":0,"delta":{}}],"usage":{"prompt_tokens":100,"completion_tokens":7,"total_tokens":107}}`, prompt: 100, output: 7},
		{name: "other provider retains fallback", channel: constant.ChannelTypeOpenAI, last: `{"choices":[{"index":0,"delta":{}}]}`, prompt: 100},
		{name: "genuine stream error before cancellation", channel: constant.ChannelTypeDeepSeek, prefix: "data: {broken\n\n", last: `{"choices":[{"index":0,"delta":{}}]}`, prompt: 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.prefix + "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"}}]}\n\ndata: " + tc.last + "\n\n"
			c, _, resp, info := newDisconnectingImageStream(t, body, `"content":"hello"`)
			info.ChannelType, info.UpstreamModelName = tc.channel, "deepseek-flash"
			info.RelayMode, info.RelayFormat, info.DisablePing = relayconstant.RelayModeChatCompletions, types.RelayFormatOpenAI, true
			info.SetEstimatePromptTokens(100)
			usage, err := OaiStreamHandler(c, info, resp)
			require.Nil(t, err)
			require.NotNil(t, usage)
			assert.Equal(t, tc.prompt, usage.PromptTokens)
			if tc.output > 0 {
				assert.Equal(t, tc.output, usage.CompletionTokens)
			}
			assert.Equal(t, tc.estimated, c.GetString("usage_estimate_scope") == "received_output")
			if tc.prefix != "" {
				assert.True(t, info.StreamStatus.HasErrors())
			}
			if tc.estimated {
				assert.Equal(t, usage.CompletionTokens, usage.TotalTokens)
				assert.Equal(t, string(relaycommon.ResponseOutcomeCancelled), info.StreamStatus.ResponseOutcome())
			}
		})
	}
}

func TestObserveStreamChoicesDedupesFunctionCallNames(t *testing.T) {
	info := &relaycommon.RelayInfo{StreamStatus: relaycommon.NewStreamStatus()}
	seen := make(map[string]struct{})
	var names []string

	chunks := []string{
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"get_weather","arguments":""}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"q\":"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"x\"}"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"c2","type":"function","function":{"name":"get_time","arguments":""}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"{}"}}]}}]}`,
	}
	for _, chunk := range chunks {
		observeStreamChoices(info, chunk, seen, &names)
	}

	require.Len(t, names, 2)
	assert.Equal(t, []string{"get_weather", "get_time"}, names)
	assert.Empty(t, info.StreamStatus.ResponseOutcome(), "tool call deltas carry no finish reason")

	observeStreamChoices(info, `{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`, seen, &names)
	assert.Equal(t, "completed", info.StreamStatus.ResponseOutcome())
	assert.False(t, info.PerformanceBusinessRejection)

	filtered := &relaycommon.RelayInfo{StreamStatus: relaycommon.NewStreamStatus()}
	observeStreamChoices(filtered, `{"choices":[{"index":0,"delta":{},"finish_reason":"content_filter"}]}`, map[string]struct{}{}, &names)
	assert.True(t, filtered.PerformanceBusinessRejection)
}
