package model

import (
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

const (
	logOtherAdminInfoKey    = "admin_info"
	logOtherRootInfoKey     = "root_info"
	logOtherAuditInfoKey    = "audit_info"
	logOtherContentPartsKey = "content_parts"
)

// legacySensitiveLogOtherKeys are historical top-level fields that must never
// be written via SetPublic and must be stripped from user-visible projections.
var legacySensitiveLogOtherKeys = []string{
	"channel_id",
	"channel_name",
	"channel_type",
	"reject_reason",
	"ingress_host",
	"ingress_name",
	"node_display_name",
}

type logOtherVisibility int

const (
	logOtherVisibilityUser logOtherVisibility = iota
	logOtherVisibilityAdmin
	logOtherVisibilityRoot
)

// LogOther separates usage-log metadata by the audience allowed to see it.
// Its maps stay private so callers cannot accidentally place privileged fields
// in the user-visible top level.
type LogOther struct {
	public    map[string]any
	adminInfo map[string]any
	rootInfo  map[string]any
	auditInfo map[string]any
}

func NewLogOther() *LogOther {
	return &LogOther{}
}

func isReservedLogOtherKey(key string) bool {
	switch key {
	case logOtherAdminInfoKey, logOtherRootInfoKey, logOtherAuditInfoKey:
		return true
	default:
		return slices.Contains(legacySensitiveLogOtherKeys, key)
	}
}

// SetPublic records metadata that log owners may receive from self/token log APIs.
// It rejects role-scoped and legacy-sensitive keys so new writers cannot recreate
// the historical channel/reject-reason leak.
func (o *LogOther) SetPublic(key string, value any) bool {
	if o == nil || key == "" || isReservedLogOtherKey(key) {
		return false
	}
	if o.public == nil {
		o.public = make(map[string]any)
	}
	o.public[key] = value
	return true
}

func (o *LogOther) MergePublic(values map[string]any) {
	for key, value := range values {
		o.SetPublic(key, value)
	}
}

// setContent stores structured content under content_parts, which the web
// console renders in the viewer's language, and returns the English text kept
// in the content column for exports and API callers.
func (o *LogOther) setContent(parts []*common.Message) string {
	if len(parts) == 0 {
		return ""
	}
	o.SetPublic(logOtherContentPartsKey, parts)
	texts := make([]string, 0, len(parts))
	for _, part := range parts {
		texts = append(texts, part.Error())
	}
	return strings.Join(texts, ", ")
}

func (o *LogOther) SetAdmin(key string, value any) bool {
	if o == nil || key == "" {
		return false
	}
	if o.adminInfo == nil {
		o.adminInfo = make(map[string]any)
	}
	o.adminInfo[key] = value
	return true
}

func (o *LogOther) MergeAdmin(values map[string]any) {
	for key, value := range values {
		o.SetAdmin(key, value)
	}
}

func (o *LogOther) SetRoot(key string, value any) bool {
	if o == nil || key == "" {
		return false
	}
	if o.rootInfo == nil {
		o.rootInfo = make(map[string]any)
	}
	o.rootInfo[key] = value
	return true
}

func (o *LogOther) MergeRoot(values map[string]any) {
	for key, value := range values {
		o.SetRoot(key, value)
	}
}

// WithRequestIngressHost records the actual request authority, never a
// forwarded host or an inferred historical value. Later writers keep its origin.
func (o *LogOther) WithRequestIngressHost(host string) *LogOther {
	if common.NormalizeRequestIngressHost(host) == "" {
		return o
	}
	if o == nil {
		o = NewLogOther()
	}
	if existing, _ := o.rootInfo["ingress_host"].(string); common.NormalizeRequestIngressHost(existing) == "" {
		o.SetRoot("ingress_host", host)
	}
	return o
}

func (o *LogOther) SetAudit(key string, value any) bool {
	if o == nil || key == "" {
		return false
	}
	if o.auditInfo == nil {
		o.auditInfo = make(map[string]any)
	}
	o.auditInfo[key] = value
	return true
}

func (o *LogOther) MergeAudit(values map[string]any) {
	for key, value := range values {
		o.SetAudit(key, value)
	}
}

func copyLogOtherMap(values map[string]any) map[string]any {
	if len(values) == 0 {
		return nil
	}
	copyValues := make(map[string]any, len(values))
	maps.Copy(copyValues, values)
	return copyValues
}

func (o *LogOther) toMap() map[string]any {
	result := make(map[string]any)
	if o == nil {
		return result
	}

	maps.Copy(result, o.public)
	if adminInfo := copyLogOtherMap(o.adminInfo); len(adminInfo) > 0 {
		result[logOtherAdminInfoKey] = adminInfo
	}
	if auditInfo := copyLogOtherMap(o.auditInfo); len(auditInfo) > 0 {
		result[logOtherAuditInfoKey] = auditInfo
	}
	if rootInfo := copyLogOtherMap(o.rootInfo); len(rootInfo) > 0 {
		result[logOtherRootInfoKey] = rootInfo
	}
	return result
}

func (o *LogOther) jsonString() string {
	if o == nil {
		return ""
	}
	data, err := common.Marshal(o.toMap())
	if err != nil {
		common.SysError(common.LogText("failed to marshal log other: %s", err.Error()))
		return ""
	}
	return string(data)
}

// JSONString returns the complete stored representation, including all
// privileged scopes. API projections must use the role-specific formatter.
func (o *LogOther) JSONString() string {
	return o.jsonString()
}

// ClientTool returns the stored request-source label used by usage aggregation.
func (o *LogOther) ClientTool() string {
	if o == nil {
		return ""
	}
	clientTool, _ := o.public["client_tool"].(string)
	if len(clientTool) > 64 || strings.TrimSpace(clientTool) == "" || !utf8.ValidString(clientTool) {
		return ""
	}
	for _, char := range clientTool {
		if unicode.IsControl(char) {
			return ""
		}
	}
	return clientTool
}

// Snapshot returns a detached top-level view for tests and read-only
// inspection. Mutating it cannot add or replace fields in LogOther.
func (o *LogOther) Snapshot() map[string]any {
	if o == nil {
		return nil
	}
	return o.toMap()
}

func (o *LogOther) MarshalJSON() ([]byte, error) {
	return common.Marshal(o.toMap())
}

func normalizeLegacyRejectReason(values map[string]json.RawMessage) bool {
	rejectReason, ok := values["reject_reason"]
	if !ok {
		return false
	}

	adminInfo := make(map[string]json.RawMessage)
	if rawAdminInfo, exists := values[logOtherAdminInfoKey]; exists {
		_ = common.Unmarshal(rawAdminInfo, &adminInfo)
	}
	if adminInfo == nil {
		adminInfo = make(map[string]json.RawMessage)
	}
	if _, exists := adminInfo["reject_reason"]; !exists {
		adminInfo["reject_reason"] = rejectReason
	}
	encodedAdminInfo, err := common.Marshal(adminInfo)
	if err != nil {
		return false
	}
	values[logOtherAdminInfoKey] = encodedAdminInfo
	delete(values, "reject_reason")
	return true
}

// A task or imported log keeps its original gateway rather than the node that
// later persists or displays it. Keep other JSON values lossless.
func ensureLogNodeName(log *Log, nodeName string) {
	if log == nil || strings.TrimSpace(nodeName) == "" {
		return
	}
	values := make(map[string]json.RawMessage)
	if log.Other != "" && common.UnmarshalJsonStr(log.Other, &values) != nil {
		return
	}
	if values == nil {
		values = make(map[string]json.RawMessage)
	}
	root := make(map[string]json.RawMessage)
	if raw := values[logOtherRootInfoKey]; len(raw) > 0 {
		if common.Unmarshal(raw, &root) != nil {
			return
		}
	}
	if root == nil {
		root = make(map[string]json.RawMessage)
	}
	var existing string
	if common.Unmarshal(root["node_name"], &existing) == nil && strings.TrimSpace(existing) != "" {
		return
	}
	root["node_name"], _ = common.Marshal(nodeName)
	values[logOtherRootInfoKey], _ = common.Marshal(root)
	if encoded, err := common.Marshal(values); err == nil {
		log.Other = string(encoded)
	}
}

// formatLogOtherJSON applies the role projection while keeping untouched JSON
// values as RawMessage. This preserves integers larger than JavaScript's safe
// range instead of round-tripping them through float64.
func formatLogOtherJSON(value string, visibility logOtherVisibility) string {
	return projectLogOtherJSON(value, visibility, false)
}

// projectLogOtherJSON can defer the captured request in interactive admin lists.
// Exports and clients using the full representation keep the original payload.
func projectLogOtherJSON(value string, visibility logOtherVisibility, deferBody bool) string {
	return projectLogOtherJSONWithIPLocation(value, visibility, deferBody, nil)
}

// IP locations are current local-database projections, never trusted stored metadata.
func projectLogOtherJSONWithIPLocation(value string, visibility logOtherVisibility, deferBody bool, ipLocation *common.GeoIPLocation) string {
	if value == "" && ipLocation == nil {
		return ""
	}

	var values map[string]json.RawMessage
	if value != "" && common.UnmarshalJsonStr(value, &values) != nil {
		if visibility == logOtherVisibilityRoot {
			return value
		}
		return "{}"
	}

	changed := false
	if _, exists := values["ip_location"]; exists {
		delete(values, "ip_location")
		changed = true
	}
	if ipLocation != nil {
		if encoded, err := common.Marshal(ipLocation); err == nil {
			if values == nil {
				values = make(map[string]json.RawMessage)
			}
			values["ip_location"] = encoded
			changed = true
		}
	}
	if visibility == logOtherVisibilityUser {
		for _, key := range []string{logOtherAdminInfoKey, logOtherRootInfoKey, logOtherAuditInfoKey, "client_tool", "client_tool_source", "client_tool_header", "request_purpose", "invoked_tools", "invoked_tool_counts", "tool_observation"} {
			if _, exists := values[key]; exists {
				delete(values, key)
				changed = true
			}
		}
		for _, key := range legacySensitiveLogOtherKeys {
			if _, exists := values[key]; exists {
				delete(values, key)
				changed = true
			}
		}
	} else {
		if normalizeLegacyRejectReason(values) {
			changed = true
		}
		// Gateway identity is useful to administrators without exposing root's
		// runtime diagnostics. Also projects historical root-only node labels.
		var root map[string]json.RawMessage
		_ = common.Unmarshal(values[logOtherRootInfoKey], &root)
		admin := make(map[string]json.RawMessage)
		_ = common.Unmarshal(values[logOtherAdminInfoKey], &admin)
		if admin == nil {
			admin = make(map[string]json.RawMessage)
		}
		adminChanged := false
		for _, key := range []string{"node_name", "ingress_host"} {
			var value string
			if common.Unmarshal(root[key], &value) == nil && strings.TrimSpace(value) != "" {
				if _, exists := admin[key]; !exists {
					admin[key] = root[key]
					adminChanged = true
				}
			}
		}
		// Names are presentation settings, so edits also apply to recorded hosts.
		if _, exists := admin["ingress_name"]; exists {
			delete(admin, "ingress_name")
			adminChanged = true
		}
		var ingressHost string
		if common.Unmarshal(admin["ingress_host"], &ingressHost) == nil {
			if name := operation_setting.RequestIngressHostDisplayName(ingressHost); name != "" {
				admin["ingress_name"], _ = common.Marshal(name)
				adminChanged = true
			}
		}
		if _, exists := admin["node_display_name"]; exists {
			delete(admin, "node_display_name")
			adminChanged = true
		}
		var nodeID string
		if common.Unmarshal(admin["node_name"], &nodeID) == nil {
			if name := operation_setting.NodeDisplayName(nodeID); name != "" {
				admin["node_display_name"], _ = common.Marshal(name)
				adminChanged = true
			}
		}
		if adminChanged {
			values[logOtherAdminInfoKey], _ = common.Marshal(admin)
			changed = true
		}
		if deferBody && deferLogRequestBody(values) {
			changed = true
		}
		if visibility == logOtherVisibilityAdmin {
			if _, exists := values[logOtherRootInfoKey]; exists {
				delete(values, logOtherRootInfoKey)
				changed = true
			}
		}
	}

	if !changed {
		return value
	}
	formatted, err := common.Marshal(values)
	if err != nil {
		if visibility == logOtherVisibilityRoot {
			return value
		}
		return "{}"
	}
	return string(formatted)
}

func deferLogRequestBody(values map[string]json.RawMessage) bool {
	var admin map[string]json.RawMessage
	if raw := values[logOtherAdminInfoKey]; len(raw) == 0 || common.Unmarshal(raw, &admin) != nil {
		return false
	}
	var body string
	if raw := admin["request_body"]; len(raw) == 0 || common.Unmarshal(raw, &body) != nil || body == "" {
		return false
	}
	delete(admin, "request_body")
	admin["request_body_ref"], _ = common.Marshal(logRequestBodyRef(body))
	values[logOtherAdminInfoKey], _ = common.Marshal(admin)
	return true
}

// A request can produce multiple logs in the same second, and ClickHouse log IDs
// are page positions. Match the captured content before returning a candidate.
func logRequestBodyRef(body string) string {
	return hex.EncodeToString(common.Sha256Raw([]byte(body)))
}
