package controller

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
)

type requestOriginPoint struct {
	common.GeoIPLocation
	LocationID string `json:"location_id"`
	Count      int    `json:"count"`
	LastSeen   int64  `json:"last_seen"`
}

type requestOriginSnapshot struct {
	Points              []requestOriginPoint       `json:"points"`
	Destinations        []requestOriginDestination `json:"destinations"`
	Routes              []requestOriginRoute       `json:"routes"`
	DestinationMissing  int                        `json:"destination_missing"`
	DestinationUnmapped int                        `json:"destination_unmapped"`
	Total               int                        `json:"total"`
	Located             int                        `json:"located"`
	Unmapped            int                        `json:"unmapped"`
	Private             int                        `json:"private"`
	Invalid             int                        `json:"invalid"`
	Truncated           bool                       `json:"truncated"`
	SampleStart         int64                      `json:"sample_start"`
	Cursor              string                     `json:"cursor"`
	GeoIPAvailable      bool                       `json:"geoip_available"`
	GeoIPUpdatedAt      int64                      `json:"geoip_updated_at"`
	originLocations     map[string]string
}

type requestOriginResolver interface {
	Status() (bool, int64)
	Lookup(string) (common.GeoIPLocation, string)
}

func aggregateRequestOrigins(rows []model.RequestOriginRow, resolver requestOriginResolver) requestOriginSnapshot {
	result := requestOriginSnapshot{Points: make([]requestOriginPoint, 0), Destinations: make([]requestOriginDestination, 0), Routes: make([]requestOriginRoute, 0), Total: len(rows), originLocations: make(map[string]string)}
	result.GeoIPAvailable, result.GeoIPUpdatedAt = resolver.Status()
	points := make(map[common.GeoIPLocation]struct {
		index   int
		primary bool
	})
	for _, row := range rows {
		if result.SampleStart == 0 || row.CreatedAt < result.SampleStart {
			result.SampleStart = row.CreatedAt
		}
		location, status := resolver.Lookup(row.Ip)
		if status != "located" {
			result.Unmapped++
			if status == "private" {
				result.Private++
			}
			if status == "invalid" {
				result.Invalid++
			}
			continue
		}
		result.Located++
		location.CountryCode = strings.ToUpper(strings.TrimSpace(location.CountryCode))
		location.Country = strings.TrimSpace(location.Country)
		location.Region = strings.TrimSpace(location.Region)
		location.City = strings.TrimSpace(location.City)
		municipality := ""
		municipalityZH := ""
		if location.CountryCode == "CN" {
			// A municipality subdivision is city-level evidence; district names
			// alone are ambiguous and must never identify their parent city.
			switch strings.ToLower(location.Region) {
			case "beijing", "北京", "北京市":
				municipality, municipalityZH = "Beijing", "北京"
			case "shanghai", "上海", "上海市":
				municipality, municipalityZH = "Shanghai", "上海"
			case "tianjin", "天津", "天津市":
				municipality, municipalityZH = "Tianjin", "天津"
			case "chongqing", "重庆", "重庆市":
				municipality, municipalityZH = "Chongqing", "重庆"
			}
		}
		primary := municipality == "" || strings.EqualFold(location.City, municipality) || strings.EqualFold(location.City, location.Region)
		if municipality != "" {
			location.Region, location.City = municipality, municipality
			location.RegionZH, location.CityZH = municipalityZH, municipalityZH
		}
		identity := location
		identity.CountryZH, identity.RegionZH, identity.CityZH = "", "", ""
		identity.Country = strings.ToLower(identity.Country)
		identity.Region = strings.ToLower(identity.Region)
		identity.City = strings.ToLower(identity.City)
		if identity.CountryCode != "" {
			identity.Country = ""
		}
		if identity.City != "" && identity.Region != "" && (identity.CountryCode != "" || identity.Country != "") {
			identity.Latitude, identity.Longitude = 0, 0
		}
		point, exists := points[identity]
		if !exists {
			key := fmt.Sprintf("%q/%q/%q/%q/%g/%g", identity.CountryCode, identity.Country, identity.Region, identity.City, identity.Latitude, identity.Longitude)
			id := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))[:16]
			point.index, point.primary = len(result.Points), primary
			result.Points = append(result.Points, requestOriginPoint{GeoIPLocation: location, LocationID: id})
		} else {
			current := result.Points[point.index].GeoIPLocation
			// Prefer an explicit city record, then a deterministic recorded point
			// rather than letting request order move the marker among districts.
			earlierPoint := location.Latitude < current.Latitude || (location.Latitude == current.Latitude && location.Longitude < current.Longitude)
			if (primary && !point.primary) || (primary == point.primary && earlierPoint) {
				result.Points[point.index].GeoIPLocation = location
				point.primary = primary
			}
		}
		points[identity] = point
		result.originLocations[row.Ip] = result.Points[point.index].LocationID
		result.Points[point.index].Count++
		result.Points[point.index].LastSeen = max(result.Points[point.index].LastSeen, row.CreatedAt)
	}
	slices.SortFunc(result.Points, func(a, b requestOriginPoint) int {
		if order := cmp.Compare(b.Count, a.Count); order != 0 {
			return order
		}
		return cmp.Compare(a.LocationID, b.LocationID)
	})
	return result
}

func requestOriginsFilter(c *gin.Context, all, live bool) (model.LogFilter, int, bool) {
	userID := c.GetInt("id")
	if userID <= 0 || (all && c.GetInt("role") < common.RoleAdminUser) {
		c.AbortWithStatus(http.StatusForbidden)
		return model.LogFilter{}, 0, false
	}
	if all {
		userID = 0
	}
	now := time.Now().Unix()
	filter := model.LogFilter{Category: "model", Source: model.LogSourceUsage, StartTimestamp: now - 86400, EndTimestamp: now}
	if live {
		filter.EndTimestamp = 0
	}
	for key, value := range map[string]*int64{"start_timestamp": &filter.StartTimestamp, "end_timestamp": &filter.EndTimestamp} {
		if raw, exists := c.GetQuery(key); exists {
			parsed, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || parsed <= 0 {
				common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
				return model.LogFilter{}, 0, false
			}
			*value = parsed
		}
	}
	end := filter.EndTimestamp
	if end == 0 {
		end = now
	}
	if filter.StartTimestamp > end || end-filter.StartTimestamp > 366*86400 {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return model.LogFilter{}, 0, false
	}
	if c.GetInt("role") < common.RoleAdminUser {
		start, err := limitLogTimeRange(filter.StartTimestamp, end)
		if err != nil {
			common.ApiError(c, err)
			return model.LogFilter{}, 0, false
		}
		filter.StartTimestamp = start
	}
	if all {
		filter.Username = c.Query("username")
	}
	return filter, userID, true
}

func GetRequestOriginTopology(c *gin.Context) {
	if c.GetInt("role") < common.RoleAdminUser {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
		return
	}
	c.Header("Cache-Control", "no-store")
	common.ApiSuccess(c, gin.H{
		"topology": common.RawMessage(operation_setting.RequestOriginTopologyJSONString()),
		"writable": c.GetInt("role") >= common.RoleRootUser && !common.IsSatellite(),
	})
}

func GetAllRequestOrigins(c *gin.Context)  { getRequestOrigins(c, true) }
func GetUserRequestOrigins(c *gin.Context) { getRequestOrigins(c, false) }

func getRequestOrigins(c *gin.Context, all bool) {
	filter, userID, ok := requestOriginsFilter(c, all, false)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
	defer cancel()
	cursor := model.LiveLogCursor()
	includeIngress := c.GetInt("role") >= common.RoleAdminUser
	rows, truncated, err := model.GetRequestOriginRows(ctx, filter, userID, nil, includeIngress)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	result := aggregateRequestOrigins(rows, common.DefaultGeoIPResolver())
	if includeIngress {
		addRequestOriginDestinations(ctx, &result, rows, common.DefaultGeoIPResolver(), defaultRequestOriginDNS)
	}
	result.Truncated = truncated
	// Activity committed while loading the snapshot must still animate. Live
	// pulses never increment snapshot totals, so this overlap cannot double-count.
	result.Cursor = cursor
	c.Header("Cache-Control", "no-store")
	common.ApiSuccess(c, result)
}

func StreamAllRequestOrigins(c *gin.Context)  { streamRequestOrigins(c, true) }
func StreamUserRequestOrigins(c *gin.Context) { streamRequestOrigins(c, false) }

func streamRequestOrigins(c *gin.Context, all bool) {
	filter, userID, ok := requestOriginsFilter(c, all, true)
	if !ok {
		return
	}
	lifetime := 45 * time.Second
	if expires := middleware.DashboardAccessTokenExpiry(c); expires > 0 {
		lifetime = min(lifetime, time.Until(time.Unix(expires, 0)))
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), lifetime)
	defer cancel()
	cursor := c.Query("cursor")
	if cursor == "" {
		cursor = c.GetHeader("Last-Event-ID")
	}
	if cursor == "" {
		cursor = model.LiveLogCursor()
	}
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-store, no-transform")
	c.Header("X-Accel-Buffering", "no")
	writer := http.NewResponseController(c.Writer)
	write := func(event string, data any) bool {
		if ctx.Err() != nil {
			return false
		}
		encoded, err := common.Marshal(data)
		if err != nil {
			return false
		}
		_ = writer.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, err := fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, encoded); err != nil {
			return false
		}
		err = writer.Flush()
		_ = writer.SetWriteDeadline(time.Time{})
		return err == nil
	}
	if !write("ready", struct{}{}) {
		return
	}
	check := time.NewTicker(time.Second)
	defer check.Stop()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	seen := make(map[string]bool)
	includeIngress := c.GetInt("role") >= common.RoleAdminUser
	for {
		refs, next, reset := model.LiveLogChanges(cursor, userID)
		if reset {
			write("reset", struct{}{})
			return
		}
		if len(refs) > 0 {
			rows, _, err := model.GetRequestOriginRows(ctx, filter, userID, refs, includeIngress)
			if err != nil {
				write("reset", struct{}{})
				return
			}
			fresh := rows[:0]
			for _, row := range rows {
				key := fmt.Sprintf("%d/%s", row.UserId, row.RequestId)
				if row.RequestId == "" {
					key = fmt.Sprintf("%d/%d/%d", row.UserId, row.CreatedAt, row.Id)
				}
				if !seen[key] {
					seen[key] = true
					fresh = append(fresh, row)
				}
			}
			result := aggregateRequestOrigins(fresh, common.DefaultGeoIPResolver())
			if includeIngress {
				addRequestOriginDestinations(ctx, &result, fresh, common.DefaultGeoIPResolver(), defaultRequestOriginDNS)
			}
			if (len(result.Points) > 0 || len(result.Destinations) > 0) && !write("origins", gin.H{"points": result.Points, "destinations": result.Destinations, "routes": result.Routes, "cursor": next, "emitted_at": time.Now().Unix()}) {
				return
			}
			if len(seen) > 8192 {
				write("reset", struct{}{})
				return
			}
		}
		cursor = next
		select {
		case <-ctx.Done():
			return
		case <-check.C:
		case <-heartbeat.C:
			if !write("origins", gin.H{"points": []any{}, "destinations": []any{}, "routes": []any{}, "cursor": cursor, "emitted_at": time.Now().Unix()}) {
				return
			}
		}
	}
}
