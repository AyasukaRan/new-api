package service

import (
	"bytes"
	"context"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const requestMetadataContextKey = "relay_request_metadata"

// Only names are retained, never tool arguments, response text or credentials.
// A cap applies to each SSE event, not the whole response, so long streams do
// not lose later tool calls when the independent request trace is truncated.
const requestMetadataMaxFrameBytes = 1 << 20
const requestMetadataMaxTools = 128
const requestMetadataMaxToolCalls = 4096
const requestMetadataMaxNameBytes = 256
const requestMetadataMaxUserAgentBytes = 512

type requestMetadata struct {
	activeKey         string
	progress          *relaycommon.RequestProgress
	mu                sync.Mutex
	format            types.RelayFormat
	requestedStream   bool
	stream            bool
	clientTool        string
	clientToolSource  string
	clientToolHeader  string
	requestPurpose    string
	userAgent         string
	reasoningLabel    string
	modelParameters   requestModelParameters
	buffer            []byte
	event             []byte
	droppingLine      bool
	droppingEvent     bool
	partial           bool
	seen              bool
	terminal          bool
	names             []string
	toolCalls         map[string]string
	unknownToolCounts map[string]bool
	chatNames         map[string]string
	droppedChatNames  map[string]bool
}

// BeginRequestMetadata observes the client-facing response independently of
// trace retention. Install after request parsing and before any relay attempt;
// successful handlers finish writing their response before recording usage.
func BeginRequestMetadata(c *gin.Context, info *relaycommon.RelayInfo) func() {
	if c == nil || c.Request == nil || info == nil {
		return func() {}
	}
	ua := c.Request.UserAgent()
	client := classifyRequestClient(c.Request.Header, info.Request)
	metadata := &requestMetadata{
		format:           info.RelayFormat,
		requestedStream:  info.IsStream,
		stream:           info.IsStream,
		clientTool:       client.name,
		clientToolSource: client.source,
		clientToolHeader: client.header,
		requestPurpose:   IdentifyRequestPurpose(c.Request.Header, c.Request.URL.Path, info.Request),
		userAgent:        strings.Clone(strings.ToValidUTF8(ua[:min(len(ua), requestMetadataMaxUserAgentBytes)], "")),
		reasoningLabel:   strings.Clone(requestReasoningLabel(info)),
		modelParameters:  captureRequestModelParameters(info.Request),
	}
	c.Set(requestMetadataContextKey, metadata)
	if info.IsStream && !info.IsChannelTest && (common.LogConsumeEnabled || constant.ErrorLogEnabled) {
		other := model.NewLogOther().WithRequestIngressHost(c.Request.Host)
		other.SetPublic("request_path", c.Request.URL.Path)
		transport := "sse"
		if info.ClientWs != nil {
			transport = "ws"
		}
		other.SetPublic("response_transport", transport)
		other.SetPublic("reasoning_effort", metadata.reasoningLabel)
		other.SetPublic("client_tool", metadata.clientTool)
		other.SetPublic("client_tool_source", metadata.clientToolSource)
		other.SetPublic("client_tool_header", metadata.clientToolHeader)
		if metadata.requestPurpose != "" {
			other.SetPublic("request_purpose", metadata.requestPurpose)
		}
		other.SetAdmin("user_agent", metadata.userAgent)
		started := info.StartTime
		if started.IsZero() {
			started = time.Now()
		}
		metadata.progress = relaycommon.NewRequestProgress(started)
		info.LiveProgress = metadata.progress
		if tokens := info.GetEstimatePromptTokens(); tokens > 0 {
			metadata.progress.SetInputTokens(tokens, false)
		}
		metadata.activeKey = model.BeginActiveLog(model.Log{UserId: info.UserId, RequestId: info.RequestId, CreatedAt: started.Unix(), Username: c.GetString("username"), TokenName: c.GetString("token_name"), TokenId: info.TokenId, ModelName: info.OriginModelName, IsStream: true, ChannelId: info.GetChannelID(), ChannelName: c.GetString("channel_name"), Group: info.UsingGroup, Ip: common.RequestClientIP(c), Other: other.JSONString()}, metadata.progress)
	}
	// Cancellation must remove the projection even while an upstream ignores
	// its cancelled context. Later retry updates cannot recreate a removed row.
	activeKey := metadata.activeKey
	finishActive := func() {}
	if activeKey != "" {
		stopCancelled := context.AfterFunc(c.Request.Context(), func() { model.FinishActiveLog(activeKey) })
		finishActive = func() { stopCancelled(); model.FinishActiveLog(activeKey) }
	}
	supported := info.RelayFormat == types.RelayFormatClaude ||
		info.RelayFormat == types.RelayFormatGemini && info.RelayMode != relayconstant.RelayModeEmbeddings ||
		info.RelayFormat == types.RelayFormatOpenAIResponses && info.RelayMode == relayconstant.RelayModeResponses ||
		info.RelayFormat == types.RelayFormatOpenAI && info.RelayMode == relayconstant.RelayModeChatCompletions
	if !supported || info.ClientWs != nil {
		return finishActive
	}
	writer := &requestMetadataWriter{ResponseWriter: c.Writer, metadata: metadata}
	c.Writer = writer
	return func() {
		finishActive()
		if c.Writer == writer {
			c.Writer = writer.ResponseWriter
		}
	}
}

type requestMetadataWriter struct {
	gin.ResponseWriter
	metadata *requestMetadata
}

// Each usage/error log belongs to one channel attempt. A retry must not inherit
// tool names or an incomplete observation from an earlier failed attempt.
func ResetRequestToolObservation(c *gin.Context) {
	value, _ := c.Get(requestMetadataContextKey)
	metadata, _ := value.(*requestMetadata)
	if metadata == nil {
		return
	}
	model.UpdateActiveLogChannel(metadata.activeKey, c.GetInt("channel_id"), c.GetString("channel_name"), common.GetContextKeyString(c, constant.ContextKeyUsingGroup))
	metadata.mu.Lock()
	defer metadata.mu.Unlock()
	metadata.buffer, metadata.event, metadata.names = nil, nil, nil
	metadata.chatNames, metadata.droppedChatNames = nil, nil
	metadata.toolCalls, metadata.unknownToolCounts = nil, nil
	metadata.droppingLine, metadata.droppingEvent, metadata.partial = false, false, false
	metadata.seen, metadata.terminal = false, false
}

// ObserveRequestMetadataEvent records one accepted Responses WebSocket event.
// Socket relays bypass Gin's writer, so they use the same bounded parser here
// before settling the current response.create request.
func ObserveRequestMetadataEvent(c *gin.Context, data []byte) {
	value, _ := c.Get(requestMetadataContextKey)
	metadata, _ := value.(*requestMetadata)
	if metadata == nil {
		return
	}
	metadata.mu.Lock()
	defer metadata.mu.Unlock()
	if len(data) > requestMetadataMaxFrameBytes {
		metadata.partial = true
		metadata.progress.MarkOutputIncomplete()
		return
	}
	metadata.acceptResponse(data)
}

func (w *requestMetadataWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *requestMetadataWriter) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	w.metadata.observe(data[:n], w.Header().Get("Content-Type"), err != nil)
	return n, err
}

func (w *requestMetadataWriter) WriteString(data string) (int, error) {
	n, err := w.ResponseWriter.WriteString(data)
	w.metadata.observe([]byte(data[:n]), w.Header().Get("Content-Type"), err != nil)
	return n, err
}

func (m *requestMetadata) observe(data []byte, contentType string, failed bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.partial = m.partial || failed
	if strings.Contains(contentType, "text/event-stream") {
		m.stream = true
	} else if strings.Contains(contentType, "application/json") {
		m.stream = false
	}
	if !m.stream {
		if len(m.buffer)+len(data) > requestMetadataMaxFrameBytes {
			m.partial = true
			m.progress.MarkOutputIncomplete()
			m.buffer = nil
			m.droppingEvent = true
		}
		if !m.droppingEvent {
			m.buffer = append(m.buffer, data...)
		}
		return
	}
	for len(data) > 0 {
		line, rest, complete := bytes.Cut(data, []byte{'\n'})
		if !m.droppingLine && len(m.buffer)+len(line) <= requestMetadataMaxFrameBytes {
			m.buffer = append(m.buffer, line...)
		} else {
			m.partial, m.droppingLine, m.droppingEvent = true, true, true
			m.progress.MarkOutputIncomplete()
			m.buffer = nil
		}
		if !complete {
			return
		}
		if !m.droppingLine {
			m.acceptSSELine(m.buffer)
		}
		m.buffer = m.buffer[:0]
		m.droppingLine = false
		data = rest
	}
}

func (m *requestMetadata) acceptSSELine(line []byte) {
	line = bytes.TrimSuffix(line, []byte{'\r'})
	if len(line) == 0 {
		if !m.droppingEvent && len(m.event) > 0 {
			m.acceptResponse(bytes.TrimSpace(m.event))
		}
		m.event = m.event[:0]
		m.droppingEvent = false
		return
	}
	if data, ok := bytes.CutPrefix(line, []byte("data:")); ok && !m.droppingEvent {
		data = bytes.TrimPrefix(data, []byte{' '})
		if len(m.event)+len(data)+1 > requestMetadataMaxFrameBytes {
			m.partial, m.droppingEvent = true, true
			m.progress.MarkOutputIncomplete()
			m.event = nil
			return
		}
		m.event = append(m.event, data...)
		m.event = append(m.event, '\n')
	}
}

func (m *requestMetadata) addTool(name string) bool {
	if name == "" {
		return false
	}
	if len(name) > requestMetadataMaxNameBytes || !utf8.ValidString(name) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		m.partial = true
		return false
	}
	if slices.Contains(m.names, name) {
		return true
	}
	if len(m.names) >= requestMetadataMaxTools {
		m.partial = true
		return false
	}
	m.names = append(m.names, strings.Clone(name))
	return true
}

// Repeated stream notifications describe the same call. Without a stable ID or
// position we can still name the tool, but cannot report an exact count for it.
func (m *requestMetadata) observeToolCall(name, key string) {
	if !m.addTool(name) {
		return
	}
	if key == "" || len(key) > requestMetadataMaxNameBytes {
		if m.unknownToolCounts == nil {
			m.unknownToolCounts = make(map[string]bool)
		}
		m.unknownToolCounts[strings.Clone(name)] = true
		return
	}
	if m.toolCalls == nil {
		m.toolCalls = make(map[string]string)
	}
	if prior, exists := m.toolCalls[key]; exists {
		if prior != name {
			m.partial = true
		}
		return
	}
	if len(m.toolCalls) >= requestMetadataMaxToolCalls {
		m.partial = true
		return
	}
	m.toolCalls[strings.Clone(key)] = strings.Clone(name)
}

func toolCallKey(index, id gjson.Result) string {
	if id.Type == gjson.String && len(id.Str) > 0 && len(id.Str) <= requestMetadataMaxNameBytes-len("id:") {
		return "id:" + id.Str
	}
	if index.Type == gjson.Number && len(index.Raw) <= 20 {
		return "#" + index.Raw
	}
	return ""
}

func (m *requestMetadata) acceptResponse(data []byte) {
	if bytes.Equal(data, []byte("[DONE]")) {
		m.terminal = true
		return
	}
	if !gjson.ValidBytes(data) {
		m.partial = true
		m.progress.MarkOutputIncomplete()
		return
	}
	payload := gjson.ParseBytes(data)
	if m.progress != nil {
		m.observeProgress(payload)
	}
	switch m.format {
	case types.RelayFormatOpenAI:
		choices := payload.Get("choices")
		if !choices.IsArray() {
			return
		}
		m.seen = true
		for i, choice := range choices.Array() {
			index := choice.Get("index")
			choiceKey := strconv.Itoa(i)
			if index.Type == gjson.Number {
				if len(index.Raw) > 20 {
					m.partial = true
					continue
				}
				choiceKey = index.Raw
			}
			for _, field := range []string{"message", "delta"} {
				turn := choice.Get(field)
				calls := turn.Get("tool_calls").Array()
				if legacy := turn.Get("function_call"); legacy.IsObject() {
					m.acceptChatName(choiceKey+":legacy", legacy.Get("name"), field == "delta")
				}
				for j, call := range calls {
					key := strconv.Itoa(j)
					if index := call.Get("index"); index.Type == gjson.Number {
						if len(index.Raw) > 20 {
							m.partial = true
							continue
						}
						key = index.Raw
					}
					m.acceptChatName(choiceKey+":"+key, call.Get("function.name"), field == "delta")
				}
			}
		}
	case types.RelayFormatClaude:
		switch payload.Get("type").String() {
		case "message":
			m.seen = true
			m.terminal = true
			for i, block := range payload.Get("content").Array() {
				m.acceptClaudeTool(block, "#"+strconv.Itoa(i))
			}
		case "message_start", "content_block_delta", "message_delta", "content_block_stop":
			m.seen = true
		case "content_block_start":
			m.seen = true
			block := payload.Get("content_block")
			m.acceptClaudeTool(block, toolCallKey(payload.Get("index"), block.Get("id")))
		case "message_stop":
			m.seen, m.terminal = true, true
		}
	case types.RelayFormatGemini:
		documents := []gjson.Result{payload}
		if payload.IsArray() {
			documents = payload.Array()
		}
		for _, document := range documents {
			if document.Get("candidates").IsArray() {
				m.seen = true
			}
			for ci, candidate := range document.Get("candidates").Array() {
				if candidate.Get("finishReason").String() != "" {
					m.terminal = true
				}
				for pi, part := range candidate.Get("content.parts").Array() {
					key := ""
					if !m.stream && len(documents) == 1 {
						key = strconv.Itoa(ci) + ":" + strconv.Itoa(pi)
					}
					if function := part.Get("functionCall"); function.IsObject() {
						if name := function.Get("name"); name.Type == gjson.String && name.String() != "" {
							if key == "" {
								key = toolCallKey(gjson.Result{}, function.Get("id"))
							}
							m.observeToolCall(name.String(), key)
						} else {
							m.partial = true
						}
					}
					if part.Get("executableCode").IsObject() {
						m.observeToolCall("code_execution", key)
					} else if part.Get("codeExecutionResult").IsObject() {
						m.addTool("code_execution")
					}
				}
				if len(candidate.Get("groundingMetadata.webSearchQueries").Array()) > 0 {
					m.addTool("web_search")
				}
			}
		}
	case types.RelayFormatOpenAIResponses:
		eventType := payload.Get("type").String()
		if strings.HasPrefix(eventType, "response.") {
			m.seen = true
		}
		if eventType == "response.output_item.added" || eventType == "response.output_item.done" {
			item := payload.Get("item")
			m.acceptResponsesTool(item, eventType == "response.output_item.done", toolCallKey(payload.Get("output_index"), item.Get("id")))
		}
		if eventType == "response.completed" || eventType == "response.done" || eventType == "response.incomplete" || eventType == "response.failed" || eventType == "response.cancelled" || eventType == "response.canceled" {
			m.terminal = true
			m.partial = m.partial || eventType != "response.completed" && eventType != "response.done"
			payload = payload.Get("response")
		}
		if output := payload.Get("output"); output.IsArray() {
			m.seen = true
			if status := payload.Get("status").String(); status == "incomplete" || status == "failed" {
				m.partial = true
			}
			items := output.Array()
			if len(items) > 0 {
				// A final output snapshot already includes its added/done notifications.
				m.toolCalls, m.unknownToolCounts = nil, nil
			}
			for i, item := range items {
				m.acceptResponsesTool(item, true, "#"+strconv.Itoa(i))
			}
		}
	}
}

// Observe only existing parsed payloads. Byte counts are a coarse display
// estimate, not tokenizer results; full terminal snapshots never add deltas.
// Upstream cumulative usage replaces the estimate, including an explicit zero.
func (m *requestMetadata) observeProgress(payload gjson.Result) {
	var usage gjson.Result
	inputFields, outputFields := []string{"prompt_tokens"}, []string{"completion_tokens"}
	outputBytes := 0
	switch m.format {
	case types.RelayFormatOpenAI:
		usage = payload.Get("usage")
		if m.stream {
			payload.Get("choices").ForEach(func(_, choice gjson.Result) bool {
				delta := choice.Get("delta")
				for _, field := range []string{"content", "reasoning_content", "reasoning"} {
					if text := delta.Get(field); text.Type == gjson.String {
						outputBytes += len(text.Str)
					}
				}
				if text := delta.Get("function_call.arguments"); text.Type == gjson.String {
					outputBytes += len(text.Str)
				}
				delta.Get("tool_calls").ForEach(func(_, call gjson.Result) bool {
					if text := call.Get("function.arguments"); text.Type == gjson.String {
						outputBytes += len(text.Str)
					}
					return true
				})
				return true
			})
		}
	case types.RelayFormatClaude:
		inputFields = []string{"input_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"}
		outputFields = []string{"output_tokens"}
		usage = payload.Get("usage")
		switch payload.Get("type").String() {
		case "message_start":
			usage = payload.Get("message.usage")
		case "content_block_delta":
			for _, field := range []string{"text", "thinking", "partial_json"} {
				if text := payload.Get("delta." + field); text.Type == gjson.String {
					outputBytes += len(text.Str)
				}
			}
		}
	case types.RelayFormatOpenAIResponses:
		inputFields, outputFields = []string{"input_tokens"}, []string{"output_tokens"}
		usage = payload.Get("response.usage")
		if !usage.Exists() {
			usage = payload.Get("usage")
		}
		switch payload.Get("type").String() {
		case "response.output_text.delta", "response.reasoning_text.delta", "response.reasoning_summary_text.delta", "response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
			if text := payload.Get("delta"); text.Type == gjson.String {
				outputBytes = len(text.Str)
			}
		}
	case types.RelayFormatGemini:
		if payload.IsArray() {
			payload.ForEach(func(_, document gjson.Result) bool {
				if document.IsObject() {
					m.observeProgress(document)
				}
				return true
			})
			return
		}
		inputFields = []string{"promptTokenCount", "toolUsePromptTokenCount"}
		outputFields = []string{"candidatesTokenCount", "thoughtsTokenCount"}
		usage = payload.Get("usageMetadata")
		if m.stream {
			payload.Get("candidates").ForEach(func(_, candidate gjson.Result) bool {
				candidate.Get("content.parts").ForEach(func(_, part gjson.Result) bool {
					if text := part.Get("text"); text.Type == gjson.String {
						outputBytes += len(text.Str)
					}
					return true
				})
				return true
			})
		}
	default:
		return
	}
	m.progress.AddOutputBytes(outputBytes)
	if tokens, known := observedUsageTokens(usage, inputFields); known {
		m.progress.SetInputTokens(tokens, true)
	}
	if tokens, known := observedUsageTokens(usage, outputFields); known {
		m.progress.SetOutputTokens(tokens)
	}
}

func observedUsageTokens(usage gjson.Result, fields []string) (int, bool) {
	total := 0
	for index, field := range fields {
		value := usage.Get(field)
		if index > 0 && !value.Exists() {
			continue
		}
		if value.Type != gjson.Number || !(value.Num >= 0 && value.Num <= float64(common.MaxQuota)) || math.Trunc(value.Num) != value.Num {
			return 0, false
		}
		count := int(value.Num)
		if count > common.MaxQuota-total {
			return 0, false
		}
		total += count
	}
	return total, true
}

func (m *requestMetadata) acceptChatName(key string, name gjson.Result, fragment bool) {
	if len(key) > 64 {
		m.partial = true
		return
	}
	if m.droppedChatNames[key] {
		return
	}
	if m.chatNames == nil {
		m.chatNames = make(map[string]string)
		m.droppedChatNames = make(map[string]bool)
	}
	if _, exists := m.chatNames[key]; !exists {
		if len(m.chatNames)+len(m.droppedChatNames) >= requestMetadataMaxTools {
			m.partial = true
			return
		}
		m.chatNames[key] = ""
	}
	if name.Type != gjson.String || name.String() == "" {
		return
	}
	value := name.String()
	if fragment {
		value = m.chatNames[key] + value
	}
	if len(value) > requestMetadataMaxNameBytes || !utf8.ValidString(value) || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		m.partial = true
		delete(m.chatNames, key)
		m.droppedChatNames[key] = true
		return
	}
	m.chatNames[key] = strings.Clone(value)
}

func (m *requestMetadata) acceptClaudeTool(block gjson.Result, key string) {
	if kind := block.Get("type").String(); kind == "tool_use" || kind == "server_tool_use" {
		if name := block.Get("name"); name.Type == gjson.String && name.String() != "" {
			m.observeToolCall(name.String(), key)
		} else {
			m.partial = true
		}
	}
}

func (m *requestMetadata) acceptResponsesTool(item gjson.Result, complete bool, key string) {
	kind := item.Get("type").String()
	switch kind {
	case "function_call", "custom_tool_call", "mcp_call":
		if name := item.Get("name"); name.Type == gjson.String && name.String() != "" {
			m.observeToolCall(name.String(), key)
		} else if complete {
			m.partial = true
		}
	case "web_search_call", "file_search_call", "code_interpreter_call", "computer_call", "image_generation_call", "local_shell_call", "shell_call", "apply_patch_call":
		m.observeToolCall(strings.TrimSuffix(kind, "_call"), key)
	}
}

// AppendRequestMetadata retains the top-level fields used by usage aggregation.
// Personal log projections expose reasoning effort and omit client and tool metadata.
func AppendRequestMetadata(c *gin.Context, info *relaycommon.RelayInfo, other *model.LogOther) {
	if other == nil || c == nil {
		return
	}
	if c.Request != nil {
		other.WithRequestIngressHost(c.Request.Host)
	}
	if info != nil && info.UpstreamStreamBuffered {
		other.SetPublic("upstream_stream_buffered", true)
	}
	if c.GetString("usage_estimate_scope") == "received_output" {
		other.SetPublic("usage_estimate_scope", "received_output")
	}
	// The first response and the log observation share the request clock,
	// including earlier channel attempts.
	var started time.Time
	if info != nil {
		started = info.StartTime
	}
	if started.IsZero() {
		started = common.GetContextKeyTime(c, constant.ContextKeyRequestStartTime)
	}
	if !started.IsZero() {
		elapsed := time.Since(started)
		if elapsed >= 0 {
			other.SetPublic("duration_ms", elapsed.Milliseconds())
			if info != nil && info.FirstResponseTime.After(started) {
				first := info.FirstResponseTime.Sub(started)
				if first <= elapsed {
					other.SetPublic("frt", float64(first.Milliseconds()))
				}
			}
		}
	}
	value, _ := c.Get(requestMetadataContextKey)
	metadata, _ := value.(*requestMetadata)
	if info != nil && info.ClientWs != nil {
		other.SetPublic("response_transport", "ws")
	} else if c.Writer != nil {
		written := c.Writer.Written()
		contentType, _, _ := strings.Cut(c.Writer.Header().Get("Content-Type"), ";")
		sse := strings.EqualFold(strings.TrimSpace(contentType), "text/event-stream")
		switch {
		case written && sse:
			other.SetPublic("response_transport", "sse")
		case !written && sse && metadata != nil && metadata.requestedStream:
			// The request declared streaming, but a retry or disconnect can
			// still replace these pending headers before anything is written.
			other.SetPublic("prepared_response_transport", "sse")
		case written && info != nil && !info.IsStream:
			other.SetPublic("response_transport", "http")
		}
	}
	if metadata == nil {
		if effort := requestReasoningLabel(info); effort != "" {
			other.SetPublic("reasoning_effort", effort)
		}
		return
	}
	metadata.mu.Lock()
	defer metadata.mu.Unlock()
	if metadata.userAgent != "" {
		other.SetAdmin("user_agent", metadata.userAgent)
	}
	if metadata.reasoningLabel != "" {
		other.SetPublic("reasoning_effort", metadata.reasoningLabel)
	}
	if len(metadata.modelParameters) > 0 {
		other.SetPublic("model_parameters", metadata.modelParameters)
	}
	if metadata.clientTool != "" {
		other.SetPublic("client_tool", metadata.clientTool)
		other.SetPublic("client_tool_source", metadata.clientToolSource)
		other.SetPublic("client_tool_header", metadata.clientToolHeader)
	}
	if metadata.requestPurpose != "" {
		other.SetPublic("request_purpose", metadata.requestPurpose)
	}
	if !metadata.stream {
		if len(metadata.buffer) > 0 {
			metadata.acceptResponse(metadata.buffer)
			metadata.buffer = nil
		}
	} else {
		if len(metadata.buffer) > 0 && !metadata.droppingLine {
			metadata.acceptSSELine(metadata.buffer)
			metadata.buffer = nil
		}
		metadata.acceptSSELine(nil)
	}
	for key, name := range metadata.chatNames {
		if name == "" {
			metadata.partial = true
			continue
		}
		metadata.observeToolCall(name, key)
	}
	if metadata.seen || metadata.partial {
		state := "complete"
		if metadata.partial || metadata.stream && !metadata.terminal {
			state = "partial"
		}
		names := append([]string{}, metadata.names...)
		slices.Sort(names)
		other.SetPublic("invoked_tools", names)
		if state == "complete" && len(metadata.toolCalls) > 0 {
			counts := make(map[string]int)
			// Some compatible streams switch between ID-only and index-only
			// notifications. Without the final output array, these keys cannot
			// establish whether both notifications represent distinct calls.
			firstKind := make(map[string]byte)
			for key, name := range metadata.toolCalls {
				if metadata.unknownToolCounts[name] {
					continue
				}
				if metadata.stream && (key[0] == '#' || strings.HasPrefix(key, "id:")) {
					if kind, ok := firstKind[name]; ok && kind != key[0] {
						firstKind[name] = 0
						delete(counts, name)
						continue
					}
					firstKind[name] = key[0]
				}
				counts[name]++
			}
			if len(counts) > 0 {
				other.SetPublic("invoked_tool_counts", counts)
			}
		}
		other.SetPublic("tool_observation", state)
	}
}

// Preserve explicit client values for display. Provider effort vocabularies and
// budgets are not interchangeable; RelayInfo can contain a derived or overridden
// value used by adaptors, which must not replace the original request here.
func requestReasoningLabel(info *relaycommon.RelayInfo) string {
	if info == nil {
		return ""
	}
	var mode, effort string
	switch request := info.Request.(type) {
	case *dto.ClaudeRequest:
		if request != nil {
			effort = request.GetEfforts()
			if request.Thinking != nil {
				mode = request.Thinking.Type
			}
		}
	case *dto.GeneralOpenAIRequest:
		if request != nil {
			effort = request.ReasoningEffort
			if effort == "" {
				if value := gjson.GetBytes(request.Reasoning, "effort"); value.Type == gjson.String {
					effort = value.String()
				}
			}
			if value := gjson.GetBytes(request.THINKING, "type"); value.Type == gjson.String {
				mode = value.String()
			}
		}
	case *dto.OpenAIResponsesRequest:
		if request != nil && request.Reasoning != nil {
			effort = request.Reasoning.Effort
		}
	case *dto.GeminiChatRequest:
		if request != nil && request.GenerationConfig.ThinkingConfig != nil {
			effort = request.GenerationConfig.ThinkingConfig.ThinkingLevel
		}
	}
	if effort == "" {
		effort = mode
	}
	if len(effort) > 32 || strings.IndexFunc(effort, unicode.IsControl) >= 0 {
		return ""
	}
	return effort
}

// This user-confirmed probe has two fixed examples and a two-digit addition.
// Ordinary arithmetic questions and greetings do not establish a test purpose.
var arithmeticProbePrompt = regexp.MustCompile(`\ACalculate and respond with ONLY the number, nothing else\.\n\nQ: 3 \+ 5 = \?\nA: 8\n\nQ: 12 - 7 = \?\nA: 5\n\nQ: [1-9][0-9] \+ [1-9][0-9] = \?\nA:\z`)

// IdentifyRequestPurpose adds a display label only; it never grants the
// server's channel-test privileges or changes normal relay billing.
func IdentifyRequestPurpose(header http.Header, path string, request dto.Request) string {
	userAgents := header.Values("User-Agent")
	if path != "/v1/chat/completions" || len(userAgents) != 1 || userAgents[0] != "Sub2API/DeepSeek" {
		return ""
	}
	chat, ok := request.(*dto.GeneralOpenAIRequest)
	if !ok || chat == nil || len(chat.Messages) != 1 || len(chat.Tools) != 0 || len(chat.Functions) != 0 || len(chat.FunctionCall) != 0 {
		return ""
	}
	message := chat.Messages[0]
	if message.Role != "user" || len(message.ToolCalls) != 0 || len(message.Tools) != 0 || len(message.ServerToolCalls) != 0 || message.ToolCallId != "" {
		return ""
	}
	text, ok := message.Content.(string)
	if !ok || len(text) > 256 || !arithmeticProbePrompt.MatchString(text) {
		return ""
	}
	return "test"
}

// IdentifyRequestClient returns the public source label for original client headers.
func IdentifyRequestClient(header http.Header) string {
	// Inspect original request headers only. Adaptors can inject a different
	// User-Agent/originator upstream, which does not identify the caller.
	if source := operation_setting.IdentifyConfiguredRequestSource(header); source != "" {
		return source
	}
	source := identifyBuiltinRequestClient(header)
	if source == "" {
		return ""
	}
	setting := operation_setting.BuiltinRequestSourceSettingFor(source)
	if !setting.Enabled {
		return ""
	}
	if setting.DisplayName != "" {
		return setting.DisplayName
	}
	if source == "X-Client-Name" {
		return operation_setting.NormalizeRequestSourceName(header.Get("X-Client-Name"))
	}
	return source
}

func identifyBuiltinRequestClient(header http.Header) string {
	rawUserAgent := header.Get("User-Agent")
	userAgent := strings.ToLower(rawUserAgent)
	if version, ok := strings.CutPrefix(userAgent, "codex desktop/"); ok && len(version) > 0 && version[0] >= '0' && version[0] <= '9' {
		return "Codex Desktop"
	}
	for token := range strings.FieldsSeq(userAgent) {
		product, version, ok := strings.Cut(token, "/")
		if !ok || version == "" {
			continue
		}
		if name := requestSourceCLIProducts[product]; name != "" {
			return name
		}
		if strings.HasPrefix(product, "geminicli-") {
			return "Gemini CLI"
		}
	}
	if name := requestSourceOriginators[strings.ToLower(strings.TrimSpace(header.Get("originator")))]; name != "" {
		return name
	}
	if editor := strings.ToLower(header.Get("Editor-Version")); strings.HasPrefix(editor, "aider/") && len(editor) > len("aider/") {
		return "Aider"
	}
	title := strings.ToLower(strings.TrimSpace(header.Get("X-Title")))
	referer := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(header.Get("HTTP-Referer"))), "/")
	if title == "cline" && referer == "https://cline.bot" {
		return "Cline"
	}
	if title == "aider" && referer == "https://aider.chat" {
		return "Aider"
	}
	if operation_setting.NormalizeRequestSourceName(header.Get("X-Client-Name")) != "" {
		return "X-Client-Name"
	}

	// Product names are allowlisted: a generic HTTP client cannot identify the
	// application built on top of it. Keep the most specific observed source.
	if rawUserAgent == "Sub2-authorized-native-search-test" {
		return "Sub2-authorized-native-search-test"
	}
	if sub2APIInsightUserAgent.MatchString(userAgent) {
		return "Sub2API Insight"
	}
	application, sdk, httpClient, runtime := "", "", "", ""
	hasClaude, hasElectron := false, false
	for field := range strings.FieldsSeq(userAgent) {
		token := strings.Trim(field, "();,")
		product, version, hasVersion := strings.Cut(token, "/")
		if hasVersion && version == "" {
			continue
		}
		if !hasVersion && token != "n8n" && token != "node-fetch" && token != "undici" && token != "node" && token != "ruby" {
			continue
		}
		switch product {
		case "claude":
			hasClaude = true
		case "electron":
			hasElectron = true
		}
		if application == "" {
			application = requestSourceApplications[product]
		}
		if sdk == "" {
			sdk = requestSourceSDKs[token]
			if sdk == "" && aiSDKUserAgentProduct.MatchString(token) {
				sdk = "Vercel AI SDK"
			}
			// The .NET SDK uses the assembly version rather than a language
			// suffix, accompanied by its framework in the platform comment.
			if product == "openai" && version[0] >= '0' && version[0] <= '9' && strings.Contains(userAgent, "(.net ") {
				sdk = "OpenAI .NET SDK"
			}
		}
		if httpClient == "" {
			httpClient = requestSourceHTTPClients[product]
		}
		if runtime == "" {
			runtime = requestSourceRuntimes[product]
		}
	}
	if application != "" {
		return application
	}
	if hasClaude && hasElectron {
		return "Claude Desktop"
	}
	// Extension origins are an exact product allowlist, never an authentication
	// signal. A path, joined origins, or repeated header is not a single origin.
	origin, originCount := "", 0
	for key, values := range header {
		if strings.EqualFold(key, "Origin") && len(values) > 0 {
			origin, originCount = values[0], originCount+len(values)
		}
	}
	if originCount == 1 && origin == "chrome-extension://modkelfkcfjpgbfmnbnllalkiogfofhb" {
		return "Read Frog"
	}
	if sdk != "" {
		return sdk
	}
	if httpClient != "" {
		return httpClient
	}
	if runtime != "" {
		return runtime
	}
	language := strings.ToLower(strings.TrimSpace(header.Get("X-Stainless-Lang")))
	if language == "js" || language == "ts" {
		switch strings.ToLower(strings.TrimSpace(header.Get("X-Stainless-Runtime"))) {
		case "node":
			return "Node.js"
		case "deno":
			return "Deno"
		case "bun":
			return "Bun"
		}
	}
	if source := requestSourceLanguages[language]; source != "" {
		return source
	}
	if genericJavaScriptUserAgent.MatchString(userAgent) {
		return "JavaScript client"
	}
	if desktopChromiumUserAgent.MatchString(userAgent) {
		return "Chromium browser"
	}
	// Unrecognized declarations stay unknown; only requests without any source
	// declaration are ordinary HTTP requests.
	for _, key := range []string{"User-Agent", "Originator", "Editor-Version", "X-Title", "HTTP-Referer", "X-Client-Name", "X-Stainless-Lang", "X-Stainless-Runtime"} {
		for _, value := range header.Values(key) {
			if strings.TrimSpace(value) != "" {
				return ""
			}
		}
	}
	return "Normal HTTP"
}

// The shared desktop Chromium signature does not distinguish Chrome from other
// browsers using the same user agent. Extra products (e.g. Edg or OPR) do not match.
var desktopChromiumUserAgent = regexp.MustCompile(`^mozilla/5\.0 \((windows nt [0-9.]+(; (win64|wow64|x64|x86|arm64))*|macintosh; intel mac os x [0-9_.]+|x11; (linux|cros) [a-z0-9_ .-]+)\) applewebkit/[0-9]+\.[0-9]+ \(khtml, like gecko\) chrome/[0-9]+(\.[0-9]+){3} safari/[0-9]+\.[0-9]+$`)

// Insight declares a complete run-specific user agent, not a versioned product.
// Match the UUID shape but never retain its per-run identifier in the label.
var sub2APIInsightUserAgent = regexp.MustCompile(`^sub2api-insight-groupavailability-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// These provider package suffixes are emitted by Vercel AI SDK, not an app name.
var aiSDKUserAgentProduct = regexp.MustCompile(`^ai-sdk/(openai-compatible|provider-utils)/[0-9]+\.[0-9]+\.[0-9]+(-[0-9a-z.-]+)?(\+[0-9a-z.-]+)?$`)

// P may be a minified constructor name; it identifies neither the SDK vendor nor the app.
var genericJavaScriptUserAgent = regexp.MustCompile(`^p/js (0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// These names describe an explicitly declared product, not a guess from request
// content. Applications which hide behind an SDK can opt in with X-Client-Name.
var requestSourceCLIProducts = map[string]string{
	"codex_cli_rs": "Codex CLI", "codex-cli": "Codex CLI", "codex-tui": "Codex CLI", "codex_exec": "Codex CLI",
	"codex_vscode": "Codex VS Code", "claude-cli": "Claude Code", "kimi-code-cli": "Kimi Code",
	"geminicli": "Gemini CLI", "opencode": "OpenCode", "deepseek-harness": "DeepSeek Harness", "cline": "Cline",
}

var requestSourceOriginators = map[string]string{
	"codex_cli_rs": "Codex CLI", "codex-tui": "Codex CLI", "codex_vscode": "Codex VS Code", "cline": "Cline",
}

var requestSourceApplications = map[string]string{
	"codewhale":          "CodeWhale",
	"dsprobe":            "dsprobe",
	"omp":                "Oh My Pi",
	"qbankstudio":        "QBankStudio",
	"workbuddy":          "WorkBuddy",
	"workbuddy-ai":       "WorkBuddy",
	"grok-pager":         "grok-pager",
	"grok-shell":         "grok-shell",
	"zcode":              "ZCode",
	"sub2-api":           "Sub2-API",
	"sub2api":            "Sub2-API",
	"magpie":             "magpie",
	"rikkahub-android":   "RikkaHub-Android",
	"paperradar":         "PaperRadar",
	"astrbot":            "AstrBot",
	"tavo":               "Tavo",
	"n8n":                "n8n",
	"dify":               "Dify",
	"flowise":            "Flowise",
	"langchain":          "LangChain",
	"langchain-js":       "LangChain",
	"langchain-python":   "LangChain",
	"langchain-azure-ai": "LangChain",

	"all-groups-quality-verification": "All-Groups-Quality-Verification",
	"chanshui-audit":                  "chanshui-audit",
}

var requestSourceSDKs = map[string]string{
	"openai/python":                 "OpenAI Python SDK",
	"asyncopenai/python":            "OpenAI Python SDK",
	"azureopenai/python":            "OpenAI Python SDK",
	"asyncazureopenai/python":       "OpenAI Python SDK",
	"anthropic/python":              "Anthropic Python SDK",
	"asyncanthropic/python":         "Anthropic Python SDK",
	"openai/js":                     "OpenAI JavaScript SDK",
	"azureopenai/js":                "OpenAI JavaScript SDK",
	"anthropic/js":                  "Anthropic JavaScript SDK",
	"openai/go":                     "OpenAI Go SDK",
	"anthropic/go":                  "Anthropic Go SDK",
	"openaiclientimpl/java":         "OpenAI Java SDK",
	"openaiclientasyncimpl/java":    "OpenAI Java SDK",
	"anthropicclientimpl/java":      "Anthropic Java SDK",
	"anthropicclientasyncimpl/java": "Anthropic Java SDK",
	"openai::client/ruby":           "OpenAI Ruby SDK",
	"anthropic::client/ruby":        "Anthropic Ruby SDK",
	"anthropic/php":                 "Anthropic PHP SDK",
	"anthropicclient/c#":            "Anthropic .NET SDK",
}

var requestSourceHTTPClients = map[string]string{
	"python-requests":   "Python Requests",
	"python-httpx":      "Python HTTPX",
	"aiohttp":           "Python aiohttp",
	"python-urllib":     "Python urllib",
	"curl":              "curl",
	"wget":              "Wget",
	"postmanruntime":    "Postman",
	"insomnia":          "Insomnia",
	"httpie":            "HTTPie",
	"axios":             "Axios",
	"node-fetch":        "node-fetch",
	"undici":            "Undici",
	"go-http-client":    "Go HTTP Client",
	"java-http-client":  "Java HTTP Client",
	"okhttp":            "OkHttp",
	"apache-httpclient": "Apache HttpClient",
	"guzzlehttp":        "Guzzle",
}

var requestSourceRuntimes = map[string]string{
	"dart":              "Dart",
	"bun":               "Bun",
	"python":            "Python",
	"node":              "Node.js",
	"ruby":              "Ruby",
	"java":              "Java",
	"powershell":        "PowerShell",
	"windowspowershell": "PowerShell",
}

var requestSourceLanguages = map[string]string{
	"python": "Python",
	"js":     "JavaScript",
	"ts":     "TypeScript",
	"go":     "Go",
	"java":   "Java",
	"kotlin": "Kotlin",
	"ruby":   "Ruby",
	"php":    "PHP",
	"csharp": ".NET",
	"c#":     ".NET",
	"dotnet": ".NET",
	"rust":   "Rust",
}
