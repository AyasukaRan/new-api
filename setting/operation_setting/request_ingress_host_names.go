package operation_setting

import (
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
)

const RequestIngressHostNamesOptionKey = "RequestIngressHostNames"

type ingressHostNamesSnapshot struct {
	json  string
	names map[string]string
}

var ingressHostNames atomic.Pointer[ingressHostNamesSnapshot]

func RequestIngressHostNamesJSONString() string {
	if snapshot := ingressHostNames.Load(); snapshot != nil {
		return snapshot.json
	}
	return "{}"
}

func RequestIngressHostDisplayName(host string) string {
	if snapshot := ingressHostNames.Load(); snapshot != nil {
		return snapshot.names[common.NormalizeRequestIngressHost(host)]
	}
	return ""
}

func ValidateRequestIngressHostNamesJSON(value string) error {
	_, err := parseRequestIngressHostNames(value)
	return err
}

func LoadRequestIngressHostNamesJSON(value string) error {
	snapshot, err := parseRequestIngressHostNames(value)
	if err != nil {
		return err
	}
	ingressHostNames.Store(snapshot)
	return nil
}

func parseRequestIngressHostNames(value string) (*ingressHostNamesSnapshot, error) {
	invalid := common.NewMessage("Invalid request ingress Host names")
	var raw map[string]string
	if len(value) > 64*1024 || !utf8.ValidString(value) || common.UnmarshalJsonStr(value, &raw) != nil || raw == nil || len(raw) > 100 {
		return nil, invalid
	}
	names := make(map[string]string, len(raw))
	for host, name := range raw {
		host = common.NormalizeRequestIngressHost(strings.TrimSpace(host))
		name = strings.TrimSpace(name)
		if host == "" || name == "" || utf8.RuneCountInString(name) > 80 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			return nil, invalid
		}
		if _, exists := names[host]; exists {
			return nil, invalid
		}
		names[host] = name
	}
	encoded, err := common.Marshal(names)
	if err != nil {
		return nil, err
	}
	return &ingressHostNamesSnapshot{json: string(encoded), names: names}, nil
}
