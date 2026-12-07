package deepseek

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/tokenkit"
	"github.com/gin-gonic/gin"
)

// The retained answer is bounded separately from SSE framing: long replies
// repeat their metadata on every token. Neither bound grows with duration.
const maxBufferedChatBytes = 32 << 20

// StreamChatRequest changes only transport fields, including on raw passthrough.
// Call it after parameter overrides and before the one final egress check.
func StreamChatRequest(body []byte) ([]byte, error) {
	body, err := ojson.SetBytes(body, "stream", true)
	if err != nil {
		return nil, err
	}
	return ojson.SetBytes(body, "stream_options.include_usage", true)
}

type bufferedChatTool struct {
	fields, function map[string]any
	arguments        strings.Builder
}

type bufferedChatChoice struct {
	fields, message map[string]any
	text            map[string]*strings.Builder
	tools           map[int]*bufferedChatTool
	logprobs        map[string]any
	finished        bool
}

type bufferedChat struct {
	fields         map[string]any
	choices        map[int]*bufferedChatChoice
	confirmedUsage common.RawMessage
	retained       int
}

func (b *bufferedChat) retain(size int) error {
	b.retained += size
	if b.retained > maxBufferedChatBytes {
		return errors.New("upstream chat response exceeds the buffer limit")
	}
	return nil
}

func (b *bufferedChat) set(fields map[string]any, key string, raw common.RawMessage) error {
	previous, _ := fields[key].(common.RawMessage)
	size := len(raw) - len(previous)
	if _, exists := fields[key]; !exists {
		size += len(key)
	}
	if err := b.retain(size); err != nil {
		return err
	}
	fields[key] = raw
	return nil
}

func (b *bufferedChat) appendText(builder *strings.Builder, raw common.RawMessage) error {
	if string(raw) == "null" {
		return nil
	}
	var text string
	if err := common.Unmarshal(raw, &text); err != nil {
		return errors.New("invalid upstream chat text delta")
	}
	if err := b.retain(len(text)); err != nil {
		return err
	}
	builder.WriteString(text)
	return nil
}

func (b *bufferedChat) add(data []byte, info *relaycommon.RelayInfo) (bool, error) {
	var frame map[string]common.RawMessage
	if err := common.Unmarshal(data, &frame); err != nil || frame == nil {
		return false, errors.New("invalid upstream chat stream event")
	}
	// An explicit failure can carry a real vendor bill. Keep this envelope
	// intact for OpenaiHandler's existing paid-failure path, never estimate it.
	if raw := frame["error"]; len(raw) > 0 && string(raw) != "null" {
		if usage := frame["usage"]; len(usage) > 0 && string(usage) != "null" {
			b.confirmedUsage = usage
		}
		var failure struct {
			Type string `json:"type"`
		}
		if common.Unmarshal(raw, &failure) != nil || failure.Type == "" {
			return false, errors.New("invalid upstream chat error event")
		}
		delete(b.fields, "usage")
		if len(b.confirmedUsage) > 0 {
			b.fields["usage"] = b.confirmedUsage
		}
		for key, value := range frame {
			if key == "usage" && string(value) == "null" {
				continue
			}
			if err := b.set(b.fields, key, value); err != nil {
				return false, err
			}
		}
		return true, nil
	}
	var choices []map[string]common.RawMessage
	if err := common.Unmarshal(frame["choices"], &choices); err != nil {
		return false, errors.New("invalid upstream chat choices")
	}
	// Capture a delivered terminal bill before merging answer data: even a
	// malformed or over-limit final delta does not erase the provider's bill.
	finished := make(map[int]bool, len(b.choices))
	for index, choice := range b.choices {
		finished[index] = choice.finished
	}
	for _, part := range choices {
		var index int
		if common.Unmarshal(part["index"], &index) != nil || index < 0 || index >= 128 {
			return false, errors.New("invalid upstream chat choice index")
		}
		if _, exists := finished[index]; !exists {
			finished[index] = false
		}
		if raw := part["finish_reason"]; len(raw) > 0 && string(raw) != "null" {
			var reason string
			if common.Unmarshal(raw, &reason) != nil || reason == "" {
				return false, errors.New("invalid upstream chat finish reason")
			}
			finished[index] = true
		}
	}
	terminal := len(finished) > 0
	for _, complete := range finished {
		terminal = terminal && complete
	}
	if !terminal {
		b.confirmedUsage = nil
	} else if raw := frame["usage"]; len(raw) > 0 && string(raw) != "null" {
		b.confirmedUsage = raw
	}
	for key, raw := range frame {
		if key == "choices" || key == "object" || key == "usage" && string(raw) == "null" {
			continue
		}
		if err := b.set(b.fields, key, raw); err != nil {
			return false, err
		}
	}
	for _, part := range choices {
		var index int
		if common.Unmarshal(part["index"], &index) != nil || index < 0 || index >= 128 {
			return false, errors.New("invalid upstream chat choice index")
		}
		choice := b.choices[index]
		if choice == nil {
			choice = &bufferedChatChoice{fields: map[string]any{}, message: map[string]any{}, text: map[string]*strings.Builder{}, tools: map[int]*bufferedChatTool{}, logprobs: map[string]any{}}
			b.choices[index] = choice
		}
		wasFinished := choice.finished
		for key, raw := range part {
			switch key {
			case "delta", "logprobs", "server_tool_event":
				continue
			case "finish_reason":
				if string(raw) == "null" {
					continue
				}
				var reason string
				if common.Unmarshal(raw, &reason) != nil || reason == "" {
					return false, errors.New("invalid upstream chat finish reason")
				}
				choice.finished = true
			}
			if err := b.set(choice.fields, key, raw); err != nil {
				return false, err
			}
		}
		var delta map[string]common.RawMessage
		if raw := part["delta"]; len(raw) > 0 && common.Unmarshal(raw, &delta) != nil {
			return false, errors.New("invalid upstream chat delta")
		}
		if wasFinished && len(delta) > 0 {
			return false, errors.New("upstream chat choice continued after its terminal")
		}
		for key, raw := range delta {
			if key == "role" && (string(raw) == "null" || string(raw) == `""`) {
				continue
			}
			switch key {
			case "content", "reasoning_content", "reasoning":
				if string(raw) == "null" {
					if choice.text[key] == nil {
						if err := b.set(choice.message, key, raw); err != nil {
							return false, err
						}
					}
					continue
				}
				if choice.text[key] == nil {
					if err := b.retain(len(key)); err != nil {
						return false, err
					}
					choice.text[key] = &strings.Builder{}
				}
				before := choice.text[key].Len()
				if err := b.appendText(choice.text[key], raw); err != nil {
					return false, err
				}
				if info.LiveProgress != nil {
					info.LiveProgress.AddOutputBytes(choice.text[key].Len() - before)
				}
				if choice.text[key].Len() > 0 {
					info.SetFirstResponseTime()
				}
			case "tool_calls":
				var tools []map[string]common.RawMessage
				if common.Unmarshal(raw, &tools) != nil {
					return false, errors.New("invalid upstream chat tool calls")
				}
				for _, fields := range tools {
					var toolIndex int
					if common.Unmarshal(fields["index"], &toolIndex) != nil || toolIndex < 0 || toolIndex >= 128 {
						return false, errors.New("invalid upstream chat tool index")
					}
					tool := choice.tools[toolIndex]
					if tool == nil {
						tool = &bufferedChatTool{fields: map[string]any{}, function: map[string]any{}}
						choice.tools[toolIndex] = tool
					}
					for name, value := range fields {
						if name == "index" {
							continue
						}
						if (name == "id" || name == "type") && (string(value) == "null" || string(value) == `""`) {
							continue
						}
						if name != "function" {
							if err := b.set(tool.fields, name, value); err != nil {
								return false, err
							}
							continue
						}
						var function map[string]common.RawMessage
						if common.Unmarshal(value, &function) != nil {
							return false, errors.New("invalid upstream chat function")
						}
						for field, fragment := range function {
							if field == "name" && (string(fragment) == "null" || string(fragment) == `""`) {
								continue
							}
							if field == "arguments" {
								before := tool.arguments.Len()
								if err := b.appendText(&tool.arguments, fragment); err != nil {
									return false, err
								}
								if info.LiveProgress != nil {
									info.LiveProgress.AddOutputBytes(tool.arguments.Len() - before)
								}
							} else if err := b.set(tool.function, field, fragment); err != nil {
								return false, err
							}
						}
					}
					info.SetFirstResponseTime()
				}
			default:
				// Annotation, refusal, title and server-tool snapshots are complete
				// values, unlike the text and function-argument deltas above.
				if err := b.set(choice.message, key, raw); err != nil {
					return false, err
				}
			}
		}
		if raw := part["logprobs"]; len(raw) > 0 && string(raw) != "null" {
			var probabilities map[string]common.RawMessage
			if common.Unmarshal(raw, &probabilities) != nil {
				return false, errors.New("invalid upstream chat logprobs")
			}
			for key, value := range probabilities {
				if key != "content" && key != "reasoning_content" || string(value) == "null" {
					if _, exists := choice.logprobs[key]; !exists || string(value) != "null" {
						if err := b.set(choice.logprobs, key, value); err != nil {
							return false, err
						}
					}
					continue
				}
				var entries []common.RawMessage
				if common.Unmarshal(value, &entries) != nil {
					return false, errors.New("invalid upstream chat logprobs entries")
				}
				size := len(value)
				if _, exists := choice.logprobs[key]; !exists {
					size += len(key)
				}
				if err := b.retain(size); err != nil {
					return false, err
				}
				previous, _ := choice.logprobs[key].([]common.RawMessage)
				choice.logprobs[key] = append(previous, entries...)
			}
		} else if len(raw) > 0 && len(choice.logprobs) == 0 {
			if err := b.set(choice.fields, "logprobs", raw); err != nil {
				return false, err
			}
		}
	}
	return false, nil
}

func (b *bufferedChat) complete() ([]byte, error) {
	if len(b.choices) == 0 {
		return nil, errors.New("upstream chat stream has no completed choices")
	}
	indices := make([]int, 0, len(b.choices))
	for index := range b.choices {
		indices = append(indices, index)
	}
	slices.Sort(indices)
	choices := make([]map[string]any, 0, len(indices))
	for _, index := range indices {
		choice := b.choices[index]
		if !choice.finished {
			return nil, errors.New("upstream chat stream ended before a choice finished")
		}
		for key, text := range choice.text {
			choice.message[key] = text.String()
		}
		if _, exists := choice.message["content"]; !exists {
			choice.message["content"] = nil
		}
		if _, exists := choice.message["role"]; !exists {
			choice.message["role"] = "assistant"
		}
		toolIndices := make([]int, 0, len(choice.tools))
		for i := range choice.tools {
			toolIndices = append(toolIndices, i)
		}
		slices.Sort(toolIndices)
		if len(toolIndices) > 0 {
			tools := make([]map[string]any, 0, len(toolIndices))
			for _, i := range toolIndices {
				tool := choice.tools[i]
				tool.function["arguments"] = tool.arguments.String()
				tool.fields["function"] = tool.function
				tools = append(tools, tool.fields)
			}
			choice.message["tool_calls"] = tools
		}
		choice.fields["message"] = choice.message
		if len(choice.logprobs) > 0 {
			choice.fields["logprobs"] = choice.logprobs
		}
		choices = append(choices, choice.fields)
	}
	b.fields["choices"], b.fields["object"] = choices, "chat.completion"
	delete(b.fields, "usage")
	if len(b.confirmedUsage) > 0 {
		b.fields["usage"] = b.confirmedUsage
	}
	return common.Marshal(b.fields)
}

// BufferChatResponse consumes the privacy-filtered upstream SSE without writing
// headers or data downstream. The caller then runs the normal JSON handler once.
func BufferChatResponse(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*http.Response, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)
	buffer := bufferedChat{fields: map[string]any{}, choices: map[int]*bufferedChatChoice{}}
	limited := &io.LimitedReader{R: resp.Body, N: helper.DefaultMaxScannerBufferSize + 1}
	scanner := helper.NewStreamScanner(limited, maxBufferedChatBytes)
	var result []byte
	var err error
	for scanner.Scan() {
		if limited.N <= 0 {
			err = errors.New("upstream chat stream exceeds the response size limit")
			break
		}
		data, ok := bytes.CutPrefix(scanner.Bytes(), []byte("data:"))
		data = bytes.TrimSpace(data)
		if !ok || len(data) == 0 {
			if err = c.Request.Context().Err(); err != nil {
				break
			}
			continue
		}
		if bytes.Equal(data, []byte("[DONE]")) {
			if err = c.Request.Context().Err(); err != nil {
				break
			}
			result, err = buffer.complete()
			break
		}
		var failed bool
		failed, err = buffer.add(data, info)
		if err != nil {
			break
		}
		if failed {
			result, err = common.Marshal(buffer.fields)
			break
		}
		// An already delivered terminal usage frame remains a real bill even
		// if this read raced with client cancellation. Do not read again.
		if err = c.Request.Context().Err(); err != nil {
			break
		}
	}
	if err == nil {
		err = scanner.Err()
	}
	if err == nil && result == nil {
		err = io.ErrUnexpectedEOF
	}
	if err == nil && len(result) > maxBufferedChatBytes {
		err = errors.New("upstream chat response exceeds the buffer limit")
	}
	var apiErr *types.NewAPIError
	if err != nil {
		apiErr = types.NewOpenAIError(err, types.ErrorCodeReadResponseBodyFailed, http.StatusBadGateway)
		// A terminal may be lost after an authoritative usage frame arrived.
		// Let the existing JSON failure handler validate and settle that bill.
		failure := map[string]any{"error": types.OpenAIError{Type: "upstream_error", Message: apiErr.Error(), Code: string(types.ErrorCodeReadResponseBodyFailed)}}
		if len(buffer.confirmedUsage) > 0 {
			failure["usage"] = buffer.confirmedUsage
		} else if errors.Is(err, context.Canceled) && c.Request.Context().Err() == context.Canceled {
			// A disconnected client does not erase work already received. Input
			// and cache quantities remain unknown without the provider's bill.
			var output, reasoning int
			for _, choice := range buffer.choices {
				reasoningKey := "reasoning_content"
				if choice.text[reasoningKey] == nil || choice.text[reasoningKey].Len() == 0 {
					reasoningKey = "reasoning"
				}
				for _, key := range []string{"content", reasoningKey} {
					text := choice.text[key]
					if text == nil {
						continue
					}
					count, countErr := tokenkit.CountDeepSeek(text.String())
					if countErr != nil {
						count = tokenkit.Estimate(info.UpstreamModelName, text.String())
					}
					output += count
					if key != "content" {
						reasoning += count
					}
				}
				for _, tool := range choice.tools {
					var name string
					if raw, ok := tool.function["name"].(common.RawMessage); ok {
						_ = common.Unmarshal(raw, &name)
					}
					text := name + tool.arguments.String()
					count, countErr := tokenkit.CountDeepSeek(text)
					if countErr != nil {
						count = tokenkit.Estimate(info.UpstreamModelName, text)
					}
					output += count
				}
			}
			if output > 0 {
				usage := &dto.Usage{CompletionTokens: output, TotalTokens: output}
				usage.CompletionTokenDetails.ReasoningTokens = reasoning
				failure["usage"] = usage
				common.SetContextKey(c, constant.ContextKeyLocalCountTokens, true)
				service.MarkKeyRoutingTokensEstimated(c)
				c.Set("usage_estimate_scope", "received_output")
			}
		}
		result, err = common.Marshal(failure)
		if err != nil {
			return nil, apiErr
		}
	}
	copy := *resp
	copy.Header = resp.Header.Clone()
	copy.Header.Set("Content-Type", "application/json")
	copy.Header.Del("Content-Length")
	copy.ContentLength = int64(len(result))
	copy.Body = io.NopCloser(bytes.NewReader(result))
	return &copy, apiErr
}
