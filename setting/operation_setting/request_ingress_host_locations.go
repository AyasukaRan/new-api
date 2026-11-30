package operation_setting

import (
	"net/netip"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/tidwall/gjson"
)

const RequestIngressHostLocationIPsOptionKey = "RequestIngressHostLocationIPs"

type ingressHostLocationSnapshot struct {
	json string
	ips  map[string]string
}

var ingressHostLocations atomic.Pointer[ingressHostLocationSnapshot]

func RequestIngressHostLocationIPsJSONString() string {
	if snapshot := ingressHostLocations.Load(); snapshot != nil {
		return snapshot.json
	}
	return "{}"
}

func RequestIngressHostLocationIP(host string) string {
	if snapshot := ingressHostLocations.Load(); snapshot != nil {
		return snapshot.ips[common.NormalizeRequestIngressHost(host)]
	}
	return ""
}

func ValidateRequestIngressHostLocationIPsJSON(value string) error {
	_, err := parseRequestIngressHostLocationIPs(value)
	return err
}

func LoadRequestIngressHostLocationIPsJSON(value string) error {
	snapshot, err := parseRequestIngressHostLocationIPs(value)
	if err != nil {
		return err
	}
	ingressHostLocations.Store(snapshot)
	return nil
}

func parseRequestIngressHostLocationIPs(value string) (*ingressHostLocationSnapshot, error) {
	invalid := common.NewMessage("Invalid request ingress Host location IPs")
	var raw map[string]string
	if len(value) > 64*1024 || !utf8.ValidString(value) || common.UnmarshalJsonStr(value, &raw) != nil || raw == nil || len(raw) > 100 {
		return nil, invalid
	}
	ips := make(map[string]string, len(raw))
	valid := true
	gjson.Parse(value).ForEach(func(key, value gjson.Result) bool {
		host := common.NormalizeRequestIngressHost(strings.TrimSpace(key.String()))
		address, err := netip.ParseAddr(strings.TrimSpace(value.String()))
		_, duplicate := ips[host]
		if value.Type != gjson.String || host == "" || err != nil || !common.IsPublicGeoIPAddr(address) || duplicate || len(ips) >= 100 {
			valid = false
			return false
		}
		ips[host] = address.Unmap().String()
		return true
	})
	if !valid {
		return nil, invalid
	}
	encoded, err := common.Marshal(ips)
	if err != nil {
		return nil, err
	}
	return &ingressHostLocationSnapshot{json: string(encoded), ips: ips}, nil
}
