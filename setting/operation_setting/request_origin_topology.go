package operation_setting

import (
	"math"
	"strings"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"
	"github.com/tidwall/gjson"
)

const RequestOriginTopologyOptionKey = "RequestOriginTopology"

type RequestOriginTopology struct {
	Nodes []RequestOriginTopologyNode `json:"nodes"`
	Edges []RequestOriginTopologyEdge `json:"edges"`
}

type RequestOriginTopologyNode struct {
	ID           string                         `json:"id"`
	Name         string                         `json:"name"`
	Kind         string                         `json:"kind"`
	Hosts        []string                       `json:"hosts"`
	NodeID       string                         `json:"nodeId"`
	LocationMode string                         `json:"locationMode"`
	Location     *RequestOriginTopologyLocation `json:"location,omitempty"`
	Position     *RequestOriginTopologyPosition `json:"position,omitempty"`
}

type RequestOriginTopologyLocation struct {
	CountryCode string  `json:"country_code"`
	Country     string  `json:"country"`
	Region      string  `json:"region"`
	City        string  `json:"city"`
	Latitude    float64 `json:"latitude"`
	Longitude   float64 `json:"longitude"`
}

type RequestOriginTopologyPosition struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

type RequestOriginTopologyEdge struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Target string `json:"target"`
	Kind   string `json:"kind"`
	Label  string `json:"label"`
}

// This snapshot describes the dashboard only. Relay routing and node transport
// never consume it, and readers cannot mutate the published configuration.
var requestOriginTopology atomic.Pointer[string]

func RequestOriginTopologyJSONString() string {
	if value := requestOriginTopology.Load(); value != nil {
		return *value
	}
	return `{"nodes":[],"edges":[]}`
}

func LoadRequestOriginTopologyJSON(value string) error {
	canonical, err := NormalizeRequestOriginTopologyJSON(value)
	if err != nil {
		return err
	}
	requestOriginTopology.Store(&canonical)
	return nil
}

func topologyText(value gjson.Result, minimum, maximum int, trim bool) (string, bool) {
	text := value.String()
	if trim {
		text = strings.TrimSpace(text)
	}
	length := utf8.RuneCountInString(text)
	return text, value.Type == gjson.String && length >= minimum && length <= maximum && strings.IndexFunc(text, unicode.IsControl) < 0
}

func topologyCoordinate(value gjson.Result, limit float64) bool {
	number := value.Float()
	return value.Type == gjson.Number && !math.IsNaN(number) && !math.IsInf(number, 0) && math.Abs(number) <= limit
}

// Reject repeated members before validating the shape: JSON decoders can select
// different occurrences, so validation and canonical storage must agree.
func topologyJSONMembersUnique(value gjson.Result) bool {
	valid := true
	seen := make(map[string]bool)
	value.ForEach(func(key, member gjson.Result) bool {
		if value.IsObject() {
			if seen[key.String()] {
				valid = false
				return false
			}
			seen[key.String()] = true
		}
		if member.IsObject() || member.IsArray() {
			valid = topologyJSONMembersUnique(member)
		}
		return valid
	})
	return valid
}

func NormalizeRequestOriginTopologyJSON(value string) (string, error) {
	invalid := common.NewMessage("Invalid request origin topology")
	var topology RequestOriginTopology
	if len(value) > 256*1024 || !utf8.ValidString(value) || common.UnmarshalJsonStr(value, &topology) != nil || topology.Nodes == nil || topology.Edges == nil || len(topology.Nodes) > 48 || len(topology.Edges) > 96 {
		return "", invalid
	}
	raw := gjson.Parse(value)
	if !raw.IsObject() || !topologyJSONMembersUnique(raw) || !raw.Get("nodes").IsArray() || !raw.Get("edges").IsArray() || len(raw.Get("nodes").Array()) != len(topology.Nodes) || len(raw.Get("edges").Array()) != len(topology.Edges) {
		return "", invalid
	}
	nodes, hosts := make(map[string]bool), make(map[string]bool)
	for index, source := range raw.Get("nodes").Array() {
		node := &topology.Nodes[index]
		var valid bool
		if node.ID, valid = topologyText(source.Get("id"), 1, 128, true); !valid || nodes[node.ID] {
			return "", invalid
		}
		nodes[node.ID] = true
		if node.Name, valid = topologyText(source.Get("name"), 1, 80, true); !valid {
			return "", invalid
		}
		if node.NodeID, valid = topologyText(source.Get("nodeId"), 0, 128, true); !valid {
			return "", invalid
		}
		if node.Kind != "ingress" && node.Kind != "relay" && node.Kind != "processor" {
			return "", invalid
		}
		if node.LocationMode != "auto" && node.LocationMode != "manual" && node.LocationMode != "logical" {
			return "", invalid
		}
		if node.Hosts == nil || len(node.Hosts) > 16 || !source.Get("hosts").IsArray() || len(source.Get("hosts").Array()) != len(node.Hosts) {
			return "", invalid
		}
		for i, original := range source.Get("hosts").Array() {
			host, valid := topologyText(original, 1, 255, true)
			host = strings.ToLower(host)
			if !valid || strings.ContainsAny(host, "/?#@") || strings.IndexFunc(host, unicode.IsSpace) >= 0 || hosts[host] {
				return "", invalid
			}
			node.Hosts[i], hosts[host] = host, true
		}
		location := source.Get("location")
		if node.LocationMode == "manual" && node.Location == nil || location.Exists() && !location.IsObject() {
			return "", invalid
		}
		if node.Location != nil {
			for name, limit := range map[string]int{"country_code": 2, "country": 80, "region": 80, "city": 80} {
				if _, valid := topologyText(location.Get(name), 0, limit, false); !valid {
					return "", invalid
				}
			}
			if !topologyCoordinate(location.Get("latitude"), 90) || !topologyCoordinate(location.Get("longitude"), 180) {
				return "", invalid
			}
		}
		position := source.Get("position")
		if position.Exists() && (!position.IsObject() || !topologyCoordinate(position.Get("x"), 10000) || !topologyCoordinate(position.Get("y"), 10000)) {
			return "", invalid
		}
	}
	edges := make(map[string]bool)
	for index, source := range raw.Get("edges").Array() {
		edge := &topology.Edges[index]
		var valid bool
		if edge.ID, valid = topologyText(source.Get("id"), 1, 128, true); !valid || edges[edge.ID] {
			return "", invalid
		}
		edges[edge.ID] = true
		if edge.Source, valid = topologyText(source.Get("source"), 1, 128, true); !valid || !nodes[edge.Source] {
			return "", invalid
		}
		if edge.Target, valid = topologyText(source.Get("target"), 1, 128, true); !valid || !nodes[edge.Target] || edge.Source == edge.Target {
			return "", invalid
		}
		if edge.Label, valid = topologyText(source.Get("label"), 0, 80, true); !valid {
			return "", invalid
		}
		if edge.Kind != "forward" && edge.Kind != "config_sync" && edge.Kind != "usage_sync" {
			return "", invalid
		}
	}
	encoded, err := common.Marshal(topology)
	return string(encoded), err
}
