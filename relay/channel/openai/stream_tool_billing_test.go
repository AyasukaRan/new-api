package openai

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type chatDeltaFlushWriter struct {
	gin.ResponseWriter
	flushed chan struct{}
	once    sync.Once
}

func (w *chatDeltaFlushWriter) Flush() {
	w.ResponseWriter.Flush()
	w.once.Do(func() { close(w.flushed) })
}

func TestChatStreamForwardsFirstDeltaWithoutLookahead(t *testing.T) {
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
	for _, tc := range []struct {
		name, delta, content, reasoning, tool        string
		includeUsage, forceFormat, thinkingToContent bool
	}{
		{name: "content without usage", delta: `{"content":"hello"}`, content: "hello"},
		{name: "content with usage", delta: `{"content":"hello"}`, content: "hello", includeUsage: true},
		{name: "reasoning", delta: `{"reasoning_content":"analysis"}`, reasoning: "analysis"},
		{name: "tool call", delta: `{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"weather","arguments":"{}"}}]}`, tool: "weather"},
		{name: "forced format", delta: `{"content":"hello"}`, content: "hello", forceFormat: true},
		{name: "thinking conversion", delta: `{"reasoning_content":"analysis"}`, content: "<think>\nanalysis", thinkingToContent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, recorder, resp, info := newImageTestContext(t, "", "text/event-stream", true)
			ctx, cancel := context.WithCancel(c.Request.Context())
			c.Request = c.Request.WithContext(ctx)
			writer := &chatDeltaFlushWriter{ResponseWriter: c.Writer, flushed: make(chan struct{})}
			c.Writer = writer
			upstream, producer := io.Pipe()
			resp.Body = upstream
			info.RelayFormat, info.RelayMode = types.RelayFormatOpenAI, relayconstant.RelayModeChatCompletions
			info.ChannelType, info.UpstreamModelName, info.DisablePing = constant.ChannelTypeDeepSeek, "deepseek-flash", true
			info.ShouldIncludeUsage = tc.includeUsage
			info.ChannelSetting.ForceFormat, info.ChannelSetting.ThinkingToContent = tc.forceFormat, tc.thinkingToContent
			info.ThinkingContentInfo.IsFirstThinkingContent = true
			info.SetEstimatePromptTokens(100)
			info.StartTime = time.Now()
			info.ResetFirstResponseTime()
			var workers sync.WaitGroup
			defer workers.Wait()
			defer func() { cancel(); _ = upstream.Close(); _ = producer.Close() }()
			result := make(chan struct{}, 1)
			var usage *dto.Usage
			var apiErr *types.NewAPIError
			workers.Go(func() { usage, apiErr = OaiStreamHandler(c, info, resp); result <- struct{}{} })
			written := make(chan error, 1)
			first := fmt.Sprintf("data: {\"id\":\"chat_1\",\"model\":\"deepseek-flash\",\"choices\":[{\"index\":0,\"delta\":%s}]}\n\n", tc.delta)
			workers.Go(func() { _, err := io.WriteString(producer, first); written <- err })
			select {
			case <-writer.flushed:
			case <-time.After(5 * time.Second):
				t.Fatal("first delta waited for another upstream event")
			}
			// No second event exists until the first event has reached downstream.
			require.NoError(t, <-written)
			tail := "data: {\"id\":\"chat_1\",\"model\":\"deepseek-flash\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"world\"}}]}\n\n" +
				"data: {\"id\":\"chat_1\",\"model\":\"deepseek-flash\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
				"data: {\"id\":\"chat_1\",\"model\":\"deepseek-flash\",\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":7,\"total_tokens\":107}}\n\ndata: [DONE]\n\n"
			workers.Go(func() { _, err := io.WriteString(producer, tail); written <- err; _ = producer.Close() })
			select {
			case <-result:
			case <-time.After(5 * time.Second):
				t.Fatal("stream did not complete")
			}
			require.NoError(t, <-written)
			require.Nil(t, apiErr)
			require.NotNil(t, usage)
			assert.Equal(t, 100, usage.PromptTokens)
			assert.Equal(t, 7, usage.CompletionTokens)
			assert.Equal(t, 107, usage.TotalTokens)
			var firstEvents, usageEvents, terminals int
			for line := range strings.SplitSeq(recorder.Body.String(), "\n") {
				data, ok := strings.CutPrefix(line, "data: ")
				if !ok {
					continue
				}
				if data == "[DONE]" {
					terminals++
					continue
				}
				var frame dto.ChatCompletionsStreamResponse
				require.NoError(t, common.UnmarshalJsonStr(data, &frame))
				if frame.Usage != nil {
					usageEvents++
					assert.Equal(t, 100, frame.Usage.PromptTokens)
					assert.Equal(t, 7, frame.Usage.CompletionTokens)
					assert.Equal(t, 107, frame.Usage.TotalTokens)
				}
				for _, choice := range frame.Choices {
					if tc.content != "" && choice.Delta.GetContentString() == tc.content || tc.reasoning != "" && choice.Delta.GetReasoningContent() == tc.reasoning {
						firstEvents++
					}
					for _, call := range choice.Delta.ToolCalls {
						if tc.tool != "" && call.Function.Name == tc.tool {
							firstEvents++
						}
					}
				}
			}
			assert.Equal(t, 1, firstEvents, "first event must not be duplicated by finalization")
			assert.Equal(t, 1, terminals)
			if tc.includeUsage {
				assert.Equal(t, 1, usageEvents)
			} else {
				assert.Zero(t, usageEvents)
			}
			assert.True(t, info.HasSendResponse())
			assert.Equal(t, string(relaycommon.ResponseOutcomeCompleted), info.StreamStatus.ResponseOutcome())
		})
	}
}

func TestDeepSeekStreamCancellationUsage(t *testing.T) {
	oldTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = oldTimeout })
	for _, tc := range []struct {
		name, prefix, last, disconnectAfter string
		channel, prompt, output             int
		estimated                           bool
	}{
		{name: "received output only", channel: constant.ChannelTypeDeepSeek, last: `{"choices":[{"index":0,"delta":{}}]}`, output: 1, estimated: true},
		{name: "provider usage wins", channel: constant.ChannelTypeDeepSeek, last: `{"choices":[{"index":0,"delta":{}}],"usage":{"prompt_tokens":100,"completion_tokens":7,"total_tokens":107}}`, disconnectAfter: `"prompt_tokens":100`, prompt: 100, output: 7},
		{name: "other provider retains fallback", channel: constant.ChannelTypeOpenAI, last: `{"choices":[{"index":0,"delta":{}}]}`, prompt: 100},
		{name: "genuine stream error before cancellation", channel: constant.ChannelTypeDeepSeek, prefix: "data: {broken\n\n", last: `{"choices":[{"index":0,"delta":{}}]}`, prompt: 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := tc.prefix + "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"}}]}\n\ndata: " + tc.last + "\n\n"
			disconnectAfter := tc.disconnectAfter
			if disconnectAfter == "" {
				disconnectAfter = `"content":"hello"`
			} else {
				// The provider bill must have arrived before the client cancels.
				body += "data: {\"choices\":[]}\n\n"
			}
			c, _, resp, info := newDisconnectingImageStream(t, body, disconnectAfter)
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
