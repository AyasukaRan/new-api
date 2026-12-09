package controller

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func dashboardFixture() *dto.DashboardConfig {
	panel := dto.DashboardPanel{ID: "panel-one", Title: "Requests", Source: "usage", Metric: "requests", Chart: "line", Dimension: "model"}
	panel.Layout.W, panel.Layout.H = 6, 4
	return &dto.DashboardConfig{Version: 1, Active: "board-one", Boards: []dto.PersonalDashboard{{ID: "board-one", Name: "My board", Time: dto.DashboardTime{Range: "24h", Granularity: "minute", Refresh: 5}, Panels: []dto.DashboardPanel{panel}}}}
}

func TestDashboardDataDeltaUnconfirmedAmounts(t *testing.T) {
	zero, one, sameOne, two := 0.0, 1.0, 1.0, 2.0
	for _, test := range []struct {
		name          string
		before, after model.DashboardPoint
		changed       bool
	}{
		{"confirmed subtotal increases", model.DashboardPoint{PartialValue: &one, UnconfirmedCount: 1}, model.DashboardPoint{PartialValue: &two, UnconfirmedCount: 1}, true},
		{"unconfirmed count increases", model.DashboardPoint{PartialValue: &one, UnconfirmedCount: 1}, model.DashboardPoint{PartialValue: &one, UnconfirmedCount: 2}, true},
		{"known zero arrives", model.DashboardPoint{UnconfirmedCount: 1}, model.DashboardPoint{PartialValue: &zero, UnconfirmedCount: 1}, true},
		{"usage becomes fully confirmed", model.DashboardPoint{PartialValue: &one, UnconfirmedCount: 1}, model.DashboardPoint{Value: &two}, true},
		{"confirmed evidence removed", model.DashboardPoint{PartialValue: &one, UnconfirmedCount: 1}, model.DashboardPoint{UnconfirmedCount: 1}, true},
		{"unchanged values do not resend", model.DashboardPoint{PartialValue: &one, UnconfirmedCount: 1}, model.DashboardPoint{PartialValue: &sameOne, UnconfirmedCount: 1}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.before.Ts, test.after.Ts = 1000, 1000
			before := &model.DashboardQueryResult{From: 1000, To: 2000, Series: []model.DashboardSeries{{RefID: "cost", Metric: "channel_key_official_cost", Points: []model.DashboardPoint{test.before}}}}
			after := &model.DashboardQueryResult{From: 1000, To: 2000, Series: []model.DashboardSeries{{RefID: "cost", Metric: "channel_key_official_cost", Points: []model.DashboardPoint{test.after}}}}
			update := dashboardDataDelta(before, after, false)
			assert.Equal(t, update, dashboardDataDelta(before, after, true))
			assert.Empty(t, update.RemovedSeries)
			if !test.changed {
				assert.Empty(t, update.Series)
				return
			}
			require.Len(t, update.Series, 1)
			assert.Equal(t, []model.DashboardPoint{test.after}, update.Series[0].Points)
			raw, err := common.Marshal(update)
			require.NoError(t, err)
			var decoded model.DashboardQueryResult
			require.NoError(t, common.Unmarshal(raw, &decoded))
			assert.Equal(t, after.Series, decoded.Series)
		})
	}
}

func TestDashboardDataDeltaPointRemovals(t *testing.T) {
	one, firstPeak, secondPeak, correctedPeak := 1.0, 40.0, 70.0, 75.0
	points := []model.DashboardPoint{{Ts: 1000, Value: &one}, {Ts: 2000, Value: &firstPeak}, {Ts: 3000, Value: &one}, {Ts: 4000}, {Ts: 5000, Value: &one}, {Ts: 6000, Value: &secondPeak}, {Ts: 7000, Value: &one}, {Ts: 8000, Value: &one}}
	for _, test := range []struct {
		name           string
		from, to       int64
		after, upserts []model.DashboardPoint
		removed        []int64
	}{
		{"interior reselection retains both peaks", 1000, 10000, []model.DashboardPoint{points[0], points[1], points[3], points[4], {Ts: 6000, Value: &correctedPeak}, points[6], points[7], {Ts: 9000, Value: &one}}, []model.DashboardPoint{{Ts: 6000, Value: &correctedPeak}, {Ts: 9000, Value: &one}}, []int64{3000}},
		{"deletion without upserts", 1000, 10000, []model.DashboardPoint{points[0], points[1], points[3], points[4], points[5], points[6], points[7]}, nil, []int64{3000}},
		{"window expiry needs no tombstone", 2000, 10000, points[1:], nil, nil},
		{"exclusive window end needs no tombstone", 1000, 8000, points[:7], nil, nil},
		{"removed timestamps are sorted", 1000, 10000, []model.DashboardPoint{points[0], points[1], points[3], points[5], points[7]}, nil, []int64{3000, 5000, 7000}},
		{"null remains a gap value", 1000, 10000, []model.DashboardPoint{points[0], points[1], points[2], {Ts: 4000, Value: &one}, points[4], {Ts: 6000}, points[6], points[7]}, []model.DashboardPoint{{Ts: 4000, Value: &one}, {Ts: 6000}}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := &model.DashboardQueryResult{From: 1000, To: 10000, Series: []model.DashboardSeries{{RefID: "peak", Metric: "active_requests", Labels: map[string]string{"node": "ran-us2"}, Points: points}}}
			after := &model.DashboardQueryResult{From: test.from, To: test.to, Series: []model.DashboardSeries{{RefID: "peak", Metric: "active_requests", Labels: map[string]string{"node": "ran-us2"}, Points: test.after}}}
			update := dashboardDataDelta(before, after, true)
			assert.Empty(t, update.RemovedSeries)
			if len(test.upserts) == 0 {
				assert.Empty(t, update.Series)
			} else {
				require.Len(t, update.Series, 1)
				assert.Equal(t, test.upserts, update.Series[0].Points)
			}
			raw, err := common.Marshal(update)
			require.NoError(t, err)
			var decoded struct {
				RemovedPoints []struct {
					dashboardSeriesIdentity
					Timestamps []int64 `json:"timestamps"`
				} `json:"removed_points"`
			}
			require.NoError(t, common.Unmarshal(raw, &decoded))
			if len(test.removed) == 0 {
				assert.Empty(t, decoded.RemovedPoints)
			} else {
				require.Len(t, decoded.RemovedPoints, 1)
				assert.Equal(t, "peak", decoded.RemovedPoints[0].RefID)
				assert.Equal(t, "active_requests", decoded.RemovedPoints[0].Metric)
				assert.Equal(t, after.Series[0].Labels, decoded.RemovedPoints[0].Labels)
				assert.Equal(t, test.removed, decoded.RemovedPoints[0].Timestamps)
			}
			legacy := dashboardDataDelta(before, after, false)
			assert.Empty(t, legacy.RemovedPoints)
			if len(test.removed) > 0 {
				require.Len(t, legacy.RemovedSeries, 1)
				assert.Equal(t, after.Series, legacy.Series)
			} else {
				assert.Equal(t, update, legacy)
			}
		})
	}
	before := &model.DashboardQueryResult{From: 1000, To: 10000, Series: []model.DashboardSeries{{RefID: "instant", Metric: "active_requests", Labels: map[string]string{"node": "ran-us2"}, Points: []model.DashboardPoint{{Ts: 9999, Value: &one}}}}}
	after := &model.DashboardQueryResult{From: 1000, To: 15000, Series: []model.DashboardSeries{{RefID: "instant", Metric: "active_requests", Labels: map[string]string{"node": "ran-us2"}, Points: []model.DashboardPoint{{Ts: 14999, Value: &one}}}}}
	update := dashboardDataDelta(before, after, true)
	require.Len(t, update.RemovedPoints, 1)
	assert.Equal(t, []int64{9999}, update.RemovedPoints[0].Timestamps)
	assert.Equal(t, after.Series, update.Series)
	after.Series = nil
	for _, enabled := range []bool{false, true} {
		update := dashboardDataDelta(before, after, enabled)
		assert.Empty(t, update.Series)
		assert.Empty(t, update.RemovedPoints)
		require.Len(t, update.RemovedSeries, 1)
		assert.Equal(t, "instant", update.RemovedSeries[0].RefID)
	}
}

func TestDashboardPointDeltaCapability(t *testing.T) {
	for _, test := range []struct {
		field          string
		valid, enabled bool
	}{
		{"", true, false},
		{`,"point_deltas":false`, true, false},
		{`,"point_deltas":true`, true, true},
		{`,"point_deltas":"true"`, false, false},
		{`,"point_deltas":1`, false, false},
	} {
		t.Run(test.field, func(t *testing.T) {
			context, _ := gin.CreateTestContext(httptest.NewRecorder())
			context.Set("role", common.RoleRootUser)
			context.Request = httptest.NewRequest(http.MethodPost, "/api/dashboard/stream", strings.NewReader(`{"from":1000,"to":2000,"interval_ms":1000,"queries":[{"refId":"A","metric":"requests"}]`+test.field+`}`))
			context.Request.Header.Set("Content-Type", "application/json")
			query, ok := readDashboardQuery(context)
			assert.Equal(t, test.valid, ok)
			assert.Equal(t, test.enabled, query.PointDeltas)
		})
	}
}

func TestDashboardStreamGzipNegotiation(t *testing.T) {
	for _, test := range []struct {
		name    string
		values  []string
		allowed bool
	}{
		{"absent", nil, false},
		{"identity", []string{"identity"}, false},
		{"gzip", []string{"gzip"}, true},
		{"case and whitespace", []string{"br, GZip ; Q = 0.5"}, true},
		{"multiple headers", []string{"br", "gzip;q=1.000"}, true},
		{"zero", []string{"gzip;q=0"}, false},
		{"decimal zero", []string{"gzip;q=0.000"}, false},
		{"positive fraction", []string{"gzip;q=0.001"}, true},
		{"wildcard", []string{"br, *;q=0.5"}, true},
		{"explicit refusal overrides wildcard", []string{"*;q=1", "gzip;q=0"}, false},
		{"explicit acceptance overrides wildcard", []string{"*;q=0", "gzip;q=0.5"}, true},
		{"conflicting duplicate", []string{"gzip;q=1", "gzip;q=0"}, false},
		{"substring is not a coding", []string{"not-gzip, gzip2"}, false},
		{"invalid quality", []string{"gzip;q=fast, *;q=1"}, false},
		{"invalid decimal", []string{"gzip;q=.5"}, false},
		{"too much precision", []string{"gzip;q=0.0001"}, false},
		{"greater than one", []string{"gzip;q=1.001"}, false},
		{"negative quality", []string{"gzip;q=-1"}, false},
		{"quoted quality", []string{`gzip;q="0.5"`}, false},
		{"duplicate parameter", []string{"gzip;q=0;q=1"}, false},
		{"unknown parameter", []string{"gzip;level=1"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			header := http.Header{}
			for _, value := range test.values {
				header.Add("Accept-Encoding", value)
			}
			assert.Equal(t, test.allowed, acceptsDashboardGzip(header))
		})
	}
}

func TestDashboardStreamCredentialExpiry(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for i, test := range []struct {
		name       string
		expiresIn  time.Duration
		cancel     bool
		wantStatus int
	}{
		{"expired within authentication clock skew", -time.Second, false, http.StatusUnauthorized},
		{"expires while waiting for initial query", 2 * time.Second, false, http.StatusUnauthorized},
		{"request cancellation with a valid credential", time.Minute, true, http.StatusServiceUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			identity := service.AuthIdentity{UserID: 1, SessionID: "dashboard-expiry-fixture", UserAuthVersion: 1, SessionVersion: 1}
			raw, _, err := service.IssueAccessToken(identity)
			require.NoError(t, err)
			claims := jwt.MapClaims{}
			_, _, err = jwt.NewParser().ParseUnverified(raw, claims)
			require.NoError(t, err)
			expires := time.Now().Add(test.expiresIn).Unix()
			claims["exp"] = expires
			mac := hmac.New(sha256.New, []byte(common.SessionSecret))
			_, err = mac.Write([]byte("new-api/auth/access/v1"))
			require.NoError(t, err)
			raw, err = jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(mac.Sum(nil))
			require.NoError(t, err)
			parsed, err := service.ParseAccessToken(raw)
			require.NoError(t, err, "the authentication clock-skew allowance accepts this credential")
			require.Equal(t, identity, parsed)
			rolling := false
			query := model.DashboardQuery{From: 1000000, To: 1060000, IntervalMS: 1000, Rolling: &rolling, Queries: []model.DashboardTarget{{RefID: fmt.Sprintf("expiry%d", i), Metric: "requests"}}}
			require.NoError(t, model.ValidateDashboardQuery(&query))
			body, err := common.Marshal(query)
			require.NoError(t, err)
			// Hold an already-running shared query until the request's own deadline or cancellation.
			key := sha256.Sum256(append([]byte(fmt.Sprintf("%p/%p/%s/%s/", model.DB, model.LOG_DB, os.Getenv("DASHBOARD_BUSINESS_SOURCE"), os.Getenv("DASHBOARD_METRIC_NODES"))), body...))
			release, started := make(chan struct{}), make(chan struct{})
			flight := dashboardQueries.flights.DoChan(fmt.Sprintf("%x", key), func() (any, error) {
				close(started)
				<-release
				return &model.DashboardQueryResult{From: query.From, To: query.To}, nil
			})
			<-started
			defer func() { close(release); <-flight }()
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Set("id", identity.UserID)
			c.Set("role", common.RoleRootUser)
			c.Set("session_id", identity.SessionID)
			c.Set("auth_version", identity.UserAuthVersion)
			c.Set("session_version", identity.SessionVersion)
			requestContext, cancel := context.WithCancel(t.Context())
			defer cancel()
			if test.cancel {
				cancel()
			}
			c.Request = httptest.NewRequestWithContext(requestContext, http.MethodPost, "/api/dashboard/stream", bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Request.Header.Set("Authorization", "Bearer "+raw)
			require.Equal(t, expires, middleware.DashboardAccessTokenExpiry(c))
			StreamDashboard(c)
			require.Equal(t, test.wantStatus, recorder.Code, recorder.Body.String())
			assert.NotContains(t, recorder.Header().Get("Content-Type"), "text/event-stream")
			var response struct {
				Success bool   `json:"success"`
				Code    string `json:"code"`
			}
			require.NoError(t, common.Unmarshal(recorder.Body.Bytes(), &response))
			assert.False(t, response.Success)
			if test.wantStatus == http.StatusUnauthorized {
				assert.Equal(t, "AUTH_TOKEN_EXPIRED", response.Code)
			} else {
				assert.Empty(t, response.Code)
			}
		})
	}
}

func TestPersonalDashboardDatabaseMatrix(t *testing.T) {
	for _, dialect := range []struct{ name, env string }{{"sqlite", ""}, {"mysql", "TEST_MYSQL_DSN"}, {"postgres", "TEST_POSTGRES_DSN"}} {
		t.Run(dialect.name, func(t *testing.T) {
			if dialect.env != "" && os.Getenv(dialect.env) == "" {
				t.Skip("set " + dialect.env)
			}
			db := modelManagementDB(t, dialect.name, os.Getenv(dialect.env))
			user := model.User{Username: "board-user", AffCode: "bd01", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Quota: 13579, Setting: `{"language":"en","future_setting":{"keep":true}}`}
			other := model.User{Username: "board-other", AffCode: "bd02", Role: common.RoleCommonUser, Status: common.UserStatusEnabled, Setting: `{"language":"fr"}`}
			require.NoError(t, db.Create(&user).Error)
			require.NoError(t, db.Create(&other).Error)
			route := gin.New()
			route.Use(func(c *gin.Context) { c.Set("id", user.Id); c.Set("role", common.RoleRootUser) })
			route.GET("/self/dashboards", GetPersonalDashboard)
			route.PUT("/self/dashboards", SavePersonalDashboard)
			route.PUT("/self", UpdateSelf)
			route.PUT("/preferences", UpdateUserSetting)
			request := func(method, path string, body []byte) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, path, bytes.NewReader(body))
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				route.ServeHTTP(w, r)
				return w
			}
			decode := func(w *httptest.ResponseRecorder) dto.DashboardConfigResponse {
				var result struct {
					Success bool                        `json:"success"`
					Data    dto.DashboardConfigResponse `json:"data"`
				}
				require.NoError(t, common.Unmarshal(w.Body.Bytes(), &result))
				require.True(t, result.Success, w.Body.String())
				return result.Data
			}
			initial := decode(request(http.MethodGet, "/self/dashboards?user_id="+fmt.Sprint(other.Id), nil))
			assert.Zero(t, initial.Revision)
			assert.Nil(t, initial.Config)
			config := dashboardFixture()
			payload, err := common.Marshal(dto.DashboardConfigResponse{Config: config})
			require.NoError(t, err)
			t.Run("bridge refuses writes while legacy master exists", func(t *testing.T) {
				t.Setenv("DASHBOARD_CONFIG_READ_ONLY", "true")
				assert.Equal(t, http.StatusServiceUnavailable, request(http.MethodPut, "/self/dashboards", payload).Code)
				assert.Equal(t, initial, decode(request(http.MethodGet, "/self/dashboards", nil)))
			})
			saved := decode(request(http.MethodPut, "/self/dashboards", payload))
			assert.EqualValues(t, 1, saved.Revision)
			assert.Equal(t, config, saved.Config)
			assert.Equal(t, saved, decode(request(http.MethodGet, "/self/dashboards", nil)))
			assert.Equal(t, http.StatusConflict, request(http.MethodPut, "/self/dashboards", payload).Code)
			var current model.User
			require.NoError(t, db.First(&current, user.Id).Error)
			assert.Contains(t, current.Setting, `"future_setting":{"keep":true}`)
			assert.Contains(t, current.Setting, `"language":"en"`)
			assert.Equal(t, 13579, current.Quota)
			require.NoError(t, db.First(&other, other.Id).Error)
			assert.Equal(t, `{"language":"fr"}`, other.Setting)
			// An older preference form must preserve the independent dashboard revision.
			for _, preference := range []struct{ path, body string }{{"/self", `{"language":"zh"}`}, {"/preferences", `{"notify_type":"email","notification_email":"notice@example.test","quota_warning_threshold":20}`}} {
				response := request(http.MethodPut, preference.path, []byte(preference.body))
				var result struct {
					Success bool `json:"success"`
				}
				require.NoError(t, common.Unmarshal(response.Body.Bytes(), &result))
				require.True(t, result.Success, response.Body.String())
			}
			afterPreferences, err := model.GetPersonalDashboard(user.Id)
			require.NoError(t, err)
			assert.Equal(t, saved, afterPreferences)
			require.NoError(t, db.First(&current, user.Id).Error)
			assert.Equal(t, "zh", current.GetSetting().Language)
			assert.Equal(t, "notice@example.test", current.GetSetting().NotificationEmail)
			// A pre-dashboard User snapshot used for a profile update cannot own settings.
			stale := model.User{Id: user.Id, DisplayName: "Renamed", Setting: user.Setting}
			require.NoError(t, stale.Update(false))
			afterProfile, err := model.GetPersonalDashboard(user.Id)
			require.NoError(t, err)
			assert.Equal(t, saved, afterProfile)
			require.NoError(t, db.First(&current, user.Id).Error)
			assert.Equal(t, "zh", current.GetSetting().Language)
			assert.Equal(t, "notice@example.test", current.GetSetting().NotificationEmail)

			start := make(chan struct{})
			results := make(chan error, 2)
			for range 2 {
				go func() { <-start; _, e := model.SavePersonalDashboard(user.Id, 1, config); results <- e }()
			}
			close(start)
			successes, conflicts := 0, 0
			for range 2 {
				err := <-results
				if err == nil {
					successes++
				} else if errors.Is(err, model.ErrDashboardRevisionConflict) {
					conflicts++
				} else {
					require.NoError(t, err)
				}
			}
			assert.Equal(t, 1, successes)
			assert.Equal(t, 1, conflicts)
			concurrent, err := model.GetPersonalDashboard(user.Id)
			require.NoError(t, err)
			assert.EqualValues(t, 2, concurrent.Revision)

			for _, invalid := range []string{`{"revision":2}`, `{"revision":null,"config":null}`, `{"revision":2.5,"config":null}`, `{"revision":2,"config":null,"user_id":` + fmt.Sprint(other.Id) + `}`, strings.Repeat(" ", dto.MaxDashboardConfigBytes) + `{}`} {
				assert.Equal(t, http.StatusBadRequest, request(http.MethodPut, "/self/dashboards", []byte(invalid)).Code)
			}
			for _, mutate := range []func(*dto.DashboardConfig){
				func(c *dto.DashboardConfig) { c.Boards[0].Panels[0].Source = "live" },
				func(c *dto.DashboardConfig) { c.Boards[0].Panels[0].Metric = "profit" },
				func(c *dto.DashboardConfig) {
					c.Boards[0].Panels[0].Source = "sources"
					c.Boards[0].Panels[0].Dimension = "client"
				},
				func(c *dto.DashboardConfig) { c.Boards[0].Panels[0].Filters.Username = "other" },
				func(c *dto.DashboardConfig) { c.Boards[0].Panels[0].Layout.X = 11 },
				func(c *dto.DashboardConfig) { c.Boards[0].Panels[0].Layout.Y = 4097 },
				func(c *dto.DashboardConfig) { c.Boards[0].Panels = append(c.Boards[0].Panels, c.Boards[0].Panels[0]) },
				func(c *dto.DashboardConfig) {
					c.Boards[0].Panels[0].Time = &dto.DashboardTime{Range: "15m", Granularity: "minute", Refresh: 5}
				},
			} {
				invalid := dashboardFixture()
				mutate(invalid)
				b, err := common.Marshal(dto.DashboardConfigResponse{Revision: 2, Config: invalid})
				require.NoError(t, err)
				assert.Equal(t, http.StatusBadRequest, request(http.MethodPut, "/self/dashboards", b).Code)
			}
			// A stale privileged context cannot bypass the authoritative stored role.
			afterInvalid, err := model.GetPersonalDashboard(user.Id)
			require.NoError(t, err)
			assert.Equal(t, concurrent, afterInvalid)
			require.NoError(t, db.Model(&user).Update("role", common.RoleAdminUser).Error)
			admin := dashboardFixture()
			admin.Boards[0].Panels[0].Filters.Username = "selected-user"
			privileged := admin.Boards[0].Panels[0]
			privileged.ID = "admin-profit"
			privileged.Metric = "profit"
			admin.Boards[0].Panels = append(admin.Boards[0].Panels, privileged)
			adminSaved, err := model.SavePersonalDashboard(user.Id, 2, admin)
			require.NoError(t, err)
			require.Len(t, adminSaved.Config.Boards[0].Panels, 2)
			require.NoError(t, db.First(&current, user.Id).Error)
			raw := current.Setting
			require.NoError(t, db.Model(&user).Update("role", common.RoleCommonUser).Error)
			filtered := decode(request(http.MethodGet, "/self/dashboards", nil))
			require.Len(t, filtered.Config.Boards[0].Panels, 1)
			assert.Empty(t, filtered.Config.Boards[0].Panels[0].Filters.Username)
			require.NoError(t, db.First(&current, user.Id).Error)
			assert.Equal(t, raw, current.Setting, "GET must not rewrite saved admin configuration")
			reset, err := model.SavePersonalDashboard(user.Id, 3, nil)
			require.NoError(t, err)
			assert.Nil(t, reset.Config)
			assert.EqualValues(t, 4, reset.Revision)
		})
	}
}

func TestDashboardConfigCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name, source, metric, dimension, chart string
		valid                                  bool
	}{
		{"usage cache", "usage", "cache_read", "model", "area", true},
		{"client requests", "sources", "requests", "client", "bar", true},
		{"client cache unsupported", "sources", "cache_read", "client", "stat", false},
		{"live concurrency total", "live", "concurrency", "total", "stat", true},
		{"live concurrency model unsupported", "live", "concurrency", "model", "line", false},
		{"live latency pie unsupported", "live", "latency", "total", "pie", false},
		{"live requests pie unsupported", "live", "requests", "model", "pie", false},
		{"profit pie unsupported", "usage", "profit", "model", "pie", false},
		{"unknown metric", "usage", "unknown", "model", "line", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := dashboardFixture()
			p := &c.Boards[0].Panels[0]
			p.Source, p.Metric, p.Dimension, p.Chart = tc.source, tc.metric, tc.dimension, tc.chart
			assert.Equal(t, tc.valid, c.Validate(true) == nil)
		})
	}
	c := dashboardFixture()
	p := &c.Boards[0].Panels[0]
	p.Source, p.Metric, p.Dimension = "live", "concurrency", "total"
	p.Filters.Model = "specific-model"
	assert.ErrorIs(t, c.Validate(true), dto.ErrDashboardConfigInvalid)
	p.Metric = "requests"
	p.Filters.Model = strings.Repeat("x", 129)
	assert.ErrorIs(t, c.Validate(true), dto.ErrDashboardConfigInvalid)
}

func TestLiveDashboardRequestAccess(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previousComponent := common.AppComponent
	t.Cleanup(func() { common.AppComponent = previousComponent })
	t.Setenv("PROMETHEUS_QUERY_URL", "")
	for _, tc := range []struct {
		name, path   string
		role, status int
	}{
		{"user denied", "/live", common.RoleCommonUser, http.StatusForbidden},
		{"admin allowed", "/live", common.RoleAdminUser, http.StatusOK},
		{"management requires shared monitoring", "/live", common.RoleAdminUser, http.StatusServiceUnavailable},
		{"seconds rejected", "/live?seconds=123", common.RoleAdminUser, http.StatusBadRequest},
		{"step rejected", "/live?step=2", common.RoleAdminUser, http.StatusBadRequest},
		{"fraction rejected", "/live?seconds=900.5", common.RoleAdminUser, http.StatusBadRequest},
		{"long model rejected", "/live?model=" + strings.Repeat("x", 129), common.RoleAdminUser, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			common.AppComponent = common.ComponentAll
			if tc.name == "management requires shared monitoring" {
				common.AppComponent = common.ComponentManagement
			}
			r := gin.New()
			r.GET("/live", func(c *gin.Context) { c.Set("role", tc.role); GetLiveDashboardMetrics(c) })
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
			assert.Equal(t, tc.status, w.Code)
		})
	}
}
