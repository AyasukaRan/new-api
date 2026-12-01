package model

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLogOtherScopesAndMerges(t *testing.T) {
	var other LogOther

	assert.True(t, other.SetPublic("request_path", "/v1/chat/completions"))
	other.MergePublic(map[string]any{
		"zero": 0,
	})
	assert.True(t, other.SetAdmin("use_channel", []string{"channel-a"}))
	other.MergeAdmin(map[string]any{
		"rejected": false,
	})
	assert.True(t, other.SetRoot("upstream_request_id", "upstream-private"))
	other.MergeRoot(map[string]any{
		"generation": 0,
	})
	assert.True(t, other.SetAudit("method", "POST"))
	other.MergeAudit(map[string]any{
		"success": false,
	})

	require.JSONEq(t, `{
		"request_path": "/v1/chat/completions",
		"zero": 0,
		"admin_info": {
			"use_channel": ["channel-a"],
			"rejected": false
		},
		"root_info": {
			"upstream_request_id": "upstream-private",
			"generation": 0
		},
		"audit_info": {
			"method": "POST",
			"success": false
		}
	}`, other.JSONString())
}

func TestLogOtherRejectsSensitivePublicFields(t *testing.T) {
	other := NewLogOther()

	for _, key := range []string{
		"admin_info",
		"root_info",
		"audit_info",
		"channel_id",
		"channel_name",
		"channel_type",
		"reject_reason",
		"ingress_host",
		"ingress_name",
		"node_display_name",
	} {
		assert.False(t, other.SetPublic(key, "must-not-leak"), key)
	}
	other.MergePublic(map[string]any{
		"request_path": "/v1/responses",
		"channel_name": "still-must-not-leak",
		"admin_info":   map[string]any{"secret": true},
	})

	require.JSONEq(t, `{"request_path":"/v1/responses"}`, other.JSONString())
	require.JSONEq(t, `{}`, NewLogOther().JSONString())
}

func TestLogOtherJSONStringDoesNotMutateReceiver(t *testing.T) {
	other := NewLogOther()
	require.True(t, other.SetPublic("request_path", "/v1/chat/completions"))
	require.True(t, other.SetAdmin("rejected", false))

	before := other.Snapshot()
	first := other.JSONString()
	after := other.Snapshot()
	second := other.JSONString()

	require.Equal(t, before, after)
	require.Equal(t, first, second)
}

func TestLogNodeMetadataPreservesOriginAndScopes(t *testing.T) {
	previous := operation_setting.NodeDisplayNamesJSONString()
	t.Cleanup(func() { require.NoError(t, operation_setting.LoadNodeDisplayNamesJSON(previous)) })
	require.NoError(t, operation_setting.LoadNodeDisplayNamesJSON(`{"ran-us2":"美国节点","ran-110":"家里节点"}`))
	for _, tc := range []struct {
		name     string
		other    string
		wantNode string
		wantName string
	}{
		{"new error", "", "ran-us2", "美国节点"},
		{"recorded task origin", `{"root_info":{"node_name":"ran-110","task_plugin":{"private":true}},"large":9007199254740993}`, "ran-110", "家里节点"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := &Log{Other: tc.other}
			ensureLogNodeName(row, "ran-us2")
			var stored map[string]common.RawMessage
			require.NoError(t, common.UnmarshalJsonStr(row.Other, &stored))
			var root map[string]common.RawMessage
			require.NoError(t, common.Unmarshal(stored["root_info"], &root))
			var node string
			require.NoError(t, common.Unmarshal(root["node_name"], &node))
			assert.Equal(t, tc.wantNode, node)
			for _, visibility := range []logOtherVisibility{logOtherVisibilityAdmin, logOtherVisibilityRoot} {
				var projected struct {
					Admin struct {
						NodeName    string `json:"node_name"`
						DisplayName string `json:"node_display_name"`
					} `json:"admin_info"`
				}
				require.NoError(t, common.UnmarshalJsonStr(projectLogOtherJSON(row.Other, visibility, true), &projected))
				assert.Equal(t, tc.wantNode, projected.Admin.NodeName)
				assert.Equal(t, tc.wantName, projected.Admin.DisplayName)
			}
			assert.NotContains(t, row.Other, "node_display_name", "display names must not rewrite recorded node identity")
			admin := formatLogOtherJSON(row.Other, logOtherVisibilityAdmin)
			assert.NotContains(t, admin, "task_plugin")
			assert.NotContains(t, admin, "root_info")
			owner := formatLogOtherJSON(row.Other, logOtherVisibilityUser)
			assert.NotContains(t, owner, "node_name")
			assert.NotContains(t, owner, "node_display_name")
			assert.NotContains(t, owner, tc.wantName)
			if tc.other != "" {
				assert.Contains(t, owner, "9007199254740993")
			}
		})
	}
	const recorded = `{"root_info":{"node_name":"ran-us2"},"admin_info":{"node_display_name":"stale"}}`
	require.NoError(t, operation_setting.LoadNodeDisplayNamesJSON(`{"ran-us2":"新名称"}`))
	assert.Contains(t, formatLogOtherJSON(recorded, logOtherVisibilityAdmin), "新名称")
	assert.NotContains(t, formatLogOtherJSON(recorded, logOtherVisibilityAdmin), "stale")
	assert.NotContains(t, formatLogOtherJSON(`{"admin_info":{"node_display_name":"stale"}}`, logOtherVisibilityAdmin), "node_display_name")
	assert.NotContains(t, formatLogOtherJSON(`{"root_info":{"node_name":"RAN-US2"}}`, logOtherVisibilityAdmin), "node_display_name", "node identity is case-sensitive")
	require.NoError(t, operation_setting.LoadNodeDisplayNamesJSON(`{}`))
	assert.JSONEq(t, `{"admin_info":{"node_name":"ran-us2"}}`, formatLogOtherJSON(recorded, logOtherVisibilityAdmin))
	assert.NotContains(t, formatLogOtherJSON(`{"node_display_name":"legacy-private"}`, logOtherVisibilityUser), "legacy-private")
}

func TestRequestIngressHostMetadataProjection(t *testing.T) {
	previous := operation_setting.RequestIngressHostNamesJSONString()
	t.Cleanup(func() { require.NoError(t, operation_setting.LoadRequestIngressHostNamesJSON(previous)) })
	require.NoError(t, operation_setting.LoadRequestIngressHostNamesJSON(`{"us2.example.com:8443":"美国入口"}`))
	var other *LogOther
	other = other.WithRequestIngressHost("US2.Example.COM.:08443")
	require.NotNil(t, other)
	other.WithRequestIngressHost("home.example.com")
	stored := other.JSONString()
	assert.Contains(t, stored, `"ingress_host":"US2.Example.COM.:08443"`)
	assert.NotContains(t, stored, "ingress_name", "names must not become stale stored metadata")
	for _, visibility := range []logOtherVisibility{logOtherVisibilityAdmin, logOtherVisibilityRoot} {
		var projected struct {
			Admin struct {
				Host string `json:"ingress_host"`
				Name string `json:"ingress_name"`
			} `json:"admin_info"`
		}
		require.NoError(t, common.UnmarshalJsonStr(projectLogOtherJSON(stored, visibility, true), &projected))
		assert.Equal(t, "US2.Example.COM.:08443", projected.Admin.Host)
		assert.Equal(t, "美国入口", projected.Admin.Name)
	}
	assert.NotContains(t, formatLogOtherJSON(stored, logOtherVisibilityUser), "ingress_")
	assert.Equal(t, stored, other.JSONString(), "viewing must not rewrite source metadata")
	require.NoError(t, operation_setting.LoadRequestIngressHostNamesJSON(`{"us2.example.com:8443":"新入口名称"}`))
	assert.Contains(t, formatLogOtherJSON(stored, logOtherVisibilityAdmin), "新入口名称")
	require.NoError(t, operation_setting.LoadRequestIngressHostNamesJSON(`{}`))
	assert.NotContains(t, formatLogOtherJSON(stored, logOtherVisibilityAdmin), "ingress_name")
	stale := `{"admin_info":{"ingress_host":"us2.example.com:8443","ingress_name":"stale"}}`
	assert.NotContains(t, formatLogOtherJSON(stale, logOtherVisibilityAdmin), "ingress_name")
	assert.NotContains(t, formatLogOtherJSON(`{"admin_info":{"ingress_name":"stale"}}`, logOtherVisibilityAdmin), "ingress_name")
	assert.NotContains(t, formatLogOtherJSON(`{"root_info":{"node_name":"ran-us2"}}`, logOtherVisibilityAdmin), "ingress_")
	var missing *LogOther
	assert.Nil(t, missing.WithRequestIngressHost("bad.example/path"))
}

func newRequestBodyContext(t *testing.T, contentType string, body string) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	ctx.Request.Header.Set("Content-Type", contentType)
	storage, err := common.CreateBodyStorage([]byte(body))
	require.NoError(t, err)
	t.Cleanup(func() { storage.Close() })
	ctx.Set(common.KeyBodyStorage, storage)
	return ctx
}

func enableRequestBodyLogging(t *testing.T) {
	t.Helper()
	original := common.LogRequestBodyEnabled
	t.Cleanup(func() { common.LogRequestBodyEnabled = original })
	common.LogRequestBodyEnabled = true
}

// Admins asked to see what users send; nesting the payload under admin_info is
// what keeps it out of every user-facing log projection.
func TestAttachRequestBodyIsAdminOnly(t *testing.T) {
	enableRequestBodyLogging(t)
	payload := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`

	other := NewLogOther()
	attachRequestBody(newRequestBodyContext(t, "application/json", payload), other)

	assert.Equal(t, payload, other.Snapshot()[logOtherAdminInfoKey].(map[string]any)["request_body"])
	assert.NotContains(t, formatLogOtherJSON(other.JSONString(), logOtherVisibilityUser), "request_body")
	assert.Contains(t, formatLogOtherJSON(other.JSONString(), logOtherVisibilityAdmin), "request_body")
}

func TestAttachRequestBodySkipsWhatItMustNotStore(t *testing.T) {
	payload := `{"model":"gpt-4o"}`

	t.Run("capture disabled", func(t *testing.T) {
		other := NewLogOther()
		attachRequestBody(newRequestBodyContext(t, "application/json", payload), other)
		assert.Empty(t, other.Snapshot())
	})

	// Uploads would put binary in the log and blow the size cap for no audit value.
	t.Run("non-json content type", func(t *testing.T) {
		enableRequestBodyLogging(t)
		other := NewLogOther()
		attachRequestBody(newRequestBodyContext(t, "multipart/form-data; boundary=x", payload), other)
		assert.Empty(t, other.Snapshot())
	})

	// The body storage is only present once the relay has read the request; a
	// log written before that must not try to drain a consumed http.Request.
	t.Run("no cached body storage", func(t *testing.T) {
		enableRequestBodyLogging(t)
		gin.SetMode(gin.TestMode)
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		ctx.Request.Header.Set("Content-Type", "application/json")
		other := NewLogOther()
		attachRequestBody(ctx, other)
		assert.Empty(t, other.Snapshot())
	})
}

// Bodies live inline in logs.other, which the admin log list returns for every
// row, so an oversized payload is head-truncated rather than stored whole.
func TestAttachRequestBodyTruncatesOversizedPayload(t *testing.T) {
	enableRequestBodyLogging(t)
	payload := `{"p":"` + strings.Repeat("x", maxLoggedRequestBodyBytes) + `"}`

	other := NewLogOther()
	attachRequestBody(newRequestBodyContext(t, "application/json", payload), other)

	adminInfo := other.Snapshot()[logOtherAdminInfoKey].(map[string]any)
	assert.Len(t, adminInfo["request_body"], maxLoggedRequestBodyBytes)
	assert.Equal(t, int64(len(payload)), adminInfo["request_body_truncated"])
}

func TestAttachRequestBodyLimitsDiagnosticsUnderDiskPressure(t *testing.T) {
	enableRequestBodyLogging(t)
	previousPressure := common.RequestBodyDiskPressure()
	common.ObserveRequestBodyDiskSpace(common.DiskSpaceInfo{Total: 20 << 30, Free: 1 << 30})
	t.Cleanup(func() {
		free := uint64(10 << 30)
		if previousPressure {
			free = 1 << 30
		}
		common.ObserveRequestBodyDiskSpace(common.DiskSpaceInfo{Total: 20 << 30, Free: free})
	})
	payload := `{"messages":"` + strings.Repeat("x", maxLoggedRequestBodyBytes) + `"}`
	ctx := newRequestBodyContext(t, "application/json", payload)
	other := NewLogOther()
	other.SetPublic("test_accounting_value", 123)
	attachRequestBody(ctx, other)

	adminInfo := other.Snapshot()[logOtherAdminInfoKey].(map[string]any)
	assert.Len(t, adminInfo["request_body"], 2<<10)
	assert.Equal(t, int64(len(payload)), adminInfo["request_body_truncated"])
	assert.Equal(t, 123, other.Snapshot()["test_accounting_value"])
	assert.NotContains(t, formatLogOtherJSON(other.JSONString(), logOtherVisibilityUser), "request_body")
	cached, exists := ctx.Get(common.KeyBodyStorage)
	require.True(t, exists)
	reader, err := cached.(common.BodyStorage).NewReader()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, reader.Close()) })
	original, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Equal(t, payload, string(original), "diagnostic capture must not change the original request")
}
