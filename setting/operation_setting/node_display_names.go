package operation_setting

import (
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/tidwall/gjson"
)

const NodeDisplayNamesOptionKey = "NodeDisplayNames"

type nodeDisplayNamesSnapshot struct {
	json  string
	names map[string]string
}

var nodeDisplayNames atomic.Pointer[nodeDisplayNamesSnapshot]

func NodeDisplayNamesJSONString() string {
	if snapshot := nodeDisplayNames.Load(); snapshot != nil {
		return snapshot.json
	}
	return "{}"
}

func NodeDisplayName(nodeID string) string {
	if snapshot := nodeDisplayNames.Load(); snapshot != nil {
		return snapshot.names[strings.TrimSpace(nodeID)]
	}
	return ""
}

func ValidateNodeDisplayNamesJSON(value string) error {
	_, err := parseNodeDisplayNames(value)
	return err
}

func LoadNodeDisplayNamesJSON(value string) error {
	snapshot, err := parseNodeDisplayNames(value)
	if err != nil {
		return err
	}
	nodeDisplayNames.Store(snapshot)
	return nil
}

func parseNodeDisplayNames(value string) (*nodeDisplayNamesSnapshot, error) {
	invalid := common.NewMessage("Invalid node display names")
	var raw map[string]string
	if len(value) > 64*1024 || !utf8.ValidString(value) || common.UnmarshalJsonStr(value, &raw) != nil || raw == nil || len(raw) > 100 {
		return nil, invalid
	}
	names := make(map[string]string, len(raw))
	valid := true
	// Inspect the original members as well: decoding into a map alone silently
	// accepts repeated JSON keys and would hide an ambiguous configuration.
	gjson.Parse(value).ForEach(func(key, value gjson.Result) bool {
		nodeID, name := strings.TrimSpace(key.String()), strings.TrimSpace(value.String())
		_, duplicate := names[nodeID]
		if value.Type != gjson.String || nodeID == "" || len(nodeID) > 256 || !utf8.ValidString(nodeID) || strings.IndexFunc(nodeID, unicode.IsControl) >= 0 ||
			name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 80 || strings.IndexFunc(name, unicode.IsControl) >= 0 || duplicate || len(names) >= 100 {
			valid = false
			return false
		}
		names[nodeID] = name
		return true
	})
	if !valid {
		return nil, invalid
	}
	encoded, err := common.Marshal(names)
	if err != nil {
		return nil, err
	}
	return &nodeDisplayNamesSnapshot{json: string(encoded), names: names}, nil
}
