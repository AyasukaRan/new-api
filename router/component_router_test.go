package router

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func componentTestRouter(t *testing.T, component string) *gin.Engine {
	t.Helper()
	previousComponent, previousMaster := common.AppComponent, common.IsMasterNode
	previousRegistry, previousDispatcher := jsplugin.DefaultRegistry, defaultPluginDispatcher
	common.AppComponent, common.IsMasterNode = component, false
	t.Setenv("SATELLITE_ROLE", "primary")
	t.Setenv("FRONTEND_BASE_URL", "https://console.example.invalid")
	registry := jsplugin.NewRegistry()
	jsplugin.DefaultRegistry = registry
	defaultPluginDispatcher = &pluginRouteDispatcher{registry: registry}
	t.Cleanup(func() {
		common.AppComponent, common.IsMasterNode = previousComponent, previousMaster
		jsplugin.DefaultRegistry, defaultPluginDispatcher = previousRegistry, previousDispatcher
	})
	require.NoError(t, registry.ReplaceOverrides([]*jsplugin.LoadedPlugin{
		compileRouterPlugin(t, "component-probe", "1.0.0", `[{method:"POST",path:"/vendor/component",type:"submit"}]`),
	}))
	engine := gin.New()
	SetRouter(engine, WebAssets{})
	return engine
}

func TestAppComponentSelection(t *testing.T) {
	previous, previousMaster := common.AppComponent, common.IsMasterNode
	t.Cleanup(func() { common.AppComponent, common.IsMasterNode = previous, previousMaster })
	t.Setenv("SATELLITE_ROLE", "satellite")
	common.IsMasterNode = false
	for _, value := range []string{"", "all", "gateway", "management", "sync", "trace", "jobs", "migrate"} {
		t.Run("component="+value, func(t *testing.T) {
			t.Setenv("APP_COMPONENT", value)
			require.NoError(t, common.InitAppComponent())
			if value == "" {
				value = common.ComponentAll
			}
			assert.Equal(t, value, common.AppComponent)
			assert.False(t, common.IsMasterNode)
			assert.True(t, common.IsSatellite())
		})
	}
	t.Setenv("APP_COMPONENT", "gateawy")
	require.ErrorContains(t, common.InitAppComponent(), "unsupported APP_COMPONENT")
	assert.Equal(t, common.ComponentMigrate, common.AppComponent)
}

func TestComponentRoutesPreserveAuthentication(t *testing.T) {
	setupDashboardTestDB(t)
	previousNode := common.NodeName
	common.NodeName = "component-test"
	t.Cleanup(func() { common.NodeName = previousNode })
	t.Setenv("METRICS_TOKEN", strings.Repeat("metrics-test-", 4))
	admin := model.User{Username: "component-admin", AffCode: "cadmin", Role: common.RoleAdminUser, Group: "default", Status: common.UserStatusEnabled, AuthVersion: 1}
	member := model.User{Username: "component-member", AffCode: "cmember", Role: common.RoleCommonUser, Group: "default", Status: common.UserStatusEnabled, AuthVersion: 1}
	require.NoError(t, model.DB.Create(&admin).Error)
	require.NoError(t, model.DB.Create(&member).Error)
	adminSession, err := service.CreateLoginSession(admin.Id, "password", "127.0.0.1", "component-test")
	require.NoError(t, err)
	memberSession, err := service.CreateLoginSession(member.Id, "password", "127.0.0.1", "component-test")
	require.NoError(t, err)
	for _, component := range []string{"all", "gateway", "management", "sync", "trace", "jobs", "migrate"} {
		t.Run(component, func(t *testing.T) {
			engine := componentTestRouter(t, component)
			routes := make(map[string]bool)
			for _, route := range engine.Routes() {
				routes[route.Method+" "+route.Path] = true
			}
			management, gateway := component == "all" || component == "management", component == "all" || component == "gateway"
			assert.Equal(t, management, routes["GET /api/dashboard"])
			assert.Equal(t, management, routes["POST /api/dashboard/query"])
			assert.Equal(t, management, routes["POST /api/dashboard/stream"])
			assert.Equal(t, gateway, routes["POST /v1/chat/completions"])
			assert.Equal(t, gateway, routes["GET /v1/dashboard/billing/usage"])
			assert.Equal(t, gateway, routes["GET /internal/dashboard/observations"])
			assert.Equal(t, component == "all" || component == "sync" || component == "trace", routes["POST /internal/satellite/sync"])
			assert.Equal(t, component == "all" || component == "sync", routes["POST /internal/satellite/daily-quota"])
			assert.Equal(t, component != "migrate", routes["GET /internal/metrics"])
			if management {
				assert.Equal(t, http.StatusUnauthorized, dashboardTestRequest(t, engine, "", http.MethodGet, nil).Code)
				assert.Equal(t, http.StatusForbidden, dashboardTestRequest(t, engine, memberSession.AccessToken, http.MethodGet, nil).Code)
				response := dashboardTestRequest(t, engine, adminSession.AccessToken, http.MethodGet, nil)
				assert.Equal(t, http.StatusOK, response.Code, response.Body.String())
			} else {
				assert.Equal(t, http.StatusNotFound, dashboardTestRequest(t, engine, adminSession.AccessToken, http.MethodGet, nil).Code)
			}
			pluginResponse := performPluginRequest(engine, http.MethodPost, "/vendor/component")
			if gateway {
				assert.Equal(t, http.StatusUnauthorized, performPluginRequest(engine, http.MethodGet, "/v1/models").Code)
				assert.Equal(t, http.StatusUnauthorized, pluginResponse.Code, pluginResponse.Body.String())
				request := httptest.NewRequest(http.MethodGet, "/internal/dashboard/observations", nil)
				request.RemoteAddr = "127.0.0.1:1234"
				response := httptest.NewRecorder()
				engine.ServeHTTP(response, request)
				assert.Equal(t, http.StatusUnauthorized, response.Code)
			} else {
				assert.Equal(t, http.StatusNotFound, pluginResponse.Code)
			}
			for _, peer := range []string{"127.0.0.1:1234", "203.0.113.7:1234"} {
				request := httptest.NewRequest(http.MethodGet, "/internal/health", nil)
				request.RemoteAddr = peer
				request.Header.Set("X-Forwarded-For", "127.0.0.1")
				response := httptest.NewRecorder()
				engine.ServeHTTP(response, request)
				expected := http.StatusForbidden
				if strings.HasPrefix(peer, "127.") {
					expected = http.StatusOK
				}
				if component == "migrate" {
					expected = http.StatusNotFound
				}
				assert.Equal(t, expected, response.Code)
				if expected == http.StatusOK && runtime.GOOS == "linux" && component != common.ComponentAll {
					assert.Equal(t, "1", response.Header().Get("X-New-Api-Component-Control"))
				} else {
					assert.Empty(t, response.Header().Get("X-New-Api-Component-Control"))
				}
			}
		})
	}
}

func TestComponentNodeOptionsUseLogicalIdentity(t *testing.T) {
	setupDashboardTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.SystemInstance{}))
	previousNode := common.NodeName
	common.NodeName = "home"
	t.Cleanup(func() { common.NodeName = previousNode })
	t.Setenv("SATELLITE_SYNC_NODES", `{"remote":"synthetic-node-secret"}`)
	now := common.GetTimestamp()
	for _, instance := range []struct{ key, info string }{
		{"home/gateway//first", `{"node":{"name":"home"}}`},
		{"home/management//second", `{"node":{"name":"home"}}`},
		{"other/sync/logs/third", `{"node":{"name":"other"}}`},
		{"legacy", `{}`},
	} {
		require.NoError(t, model.DB.Create(&model.SystemInstance{NodeName: instance.key, Info: instance.info, StartedAt: now, LastSeenAt: now}).Error)
	}
	root := model.User{Username: "component-root", AffCode: "croot", Role: common.RoleRootUser, Group: "default", Status: common.UserStatusEnabled, AuthVersion: 1}
	require.NoError(t, model.DB.Create(&root).Error)
	session, err := service.CreateLoginSession(root.Id, "password", "127.0.0.1", "component-test")
	require.NoError(t, err)
	engine := componentTestRouter(t, common.ComponentManagement)
	request := httptest.NewRequest(http.MethodGet, "/api/system-info/node-options", nil)
	response := httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	assert.Equal(t, http.StatusUnauthorized, response.Code)
	request = httptest.NewRequest(http.MethodGet, "/api/system-info/node-options", nil)
	request.Header.Set("Authorization", "Bearer "+session.AccessToken)
	response = httptest.NewRecorder()
	engine.ServeHTTP(response, request)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var body struct {
		Success bool     `json:"success"`
		Data    []string `json:"data"`
	}
	require.NoError(t, common.Unmarshal(response.Body.Bytes(), &body))
	assert.True(t, body.Success)
	assert.Equal(t, []string{"home", "legacy", "other", "remote"}, body.Data)
	assert.NotContains(t, response.Body.String(), "synthetic-node-secret")
}

func TestComponentSatelliteReceiverModeFence(t *testing.T) {
	setupDashboardTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.SatelliteSyncNonce{}, &model.SystemInstance{}))
	secret := strings.Repeat("component-secret-", 3)
	peers, err := common.Marshal(map[string]string{"component-us": secret})
	require.NoError(t, err)
	t.Setenv("SATELLITE_SYNC_NODES", string(peers))
	for index, test := range []struct {
		component, mode, lane string
		expected              int
	}{
		{"sync", "logs", "", http.StatusOK},
		{"sync", "logs", "logs", http.StatusOK},
		{"sync", "logs", "config", http.StatusBadRequest},
		{"sync", "config", "logs", http.StatusBadRequest},
		{"sync", "traces", "", http.StatusBadRequest},
		{"sync", "", "", http.StatusBadRequest},
		{"trace", "traces", "", http.StatusOK},
		{"trace", "logs", "", http.StatusBadRequest},
		{"trace", "config", "", http.StatusBadRequest},
		{"all", "logs", "", http.StatusOK},
		{"all", "traces", "", http.StatusOK},
		{"sync", "heartbeat", "heartbeat", http.StatusOK},
	} {
		t.Run(test.component+"/"+test.mode+"/"+test.lane, func(t *testing.T) {
			t.Setenv("SYNC_LANE", test.lane)
			engine := componentTestRouter(t, test.component)
			payload := service.SatelliteSyncRequest{Version: 1, Mode: test.mode}
			if test.mode == "heartbeat" {
				now := common.GetTimestamp()
				payload.Instance = &service.SystemInstanceInfo{SchemaVersion: 1, Node: common.NodeIdentity{Name: "component-us"}, Role: service.SystemInstanceRoleInfo{IsSatellite: true}, Runtime: service.SystemInstanceRuntimeInfo{Version: "synthetic", StartedAt: now - 60}}
				for index := range 64 {
					payload.Instance.Components = append(payload.Instance.Components, service.SystemComponentSnapshot{
						Component: service.SystemComponentIdentity{Name: common.ComponentGateway, Instance: fmt.Sprintf("synthetic-%03d", index), State: service.SystemComponentReady, StateChangedAt: now - 10, ActiveRequests: common.GetPointer(int64(0))},
						Runtime:   service.SystemInstanceRuntimeInfo{Version: strings.Repeat("v", 128), GOOS: "linux", GOARCH: "amd64", StartedAt: now - 60},
						Host:      service.SystemInstanceHostInfo{Hostname: "synthetic-private-component-host"}, LastSeenAt: now - 3,
					})
				}
			}
			body, err := common.Marshal(payload)
			require.NoError(t, err)
			if test.mode == "heartbeat" {
				require.Greater(t, len(body), 20<<10)
			}
			stamp, nonce := fmt.Sprint(time.Now().Unix()), fmt.Sprintf("%048x", index+1)
			request := httptest.NewRequest(http.MethodPost, service.SatelliteSyncPath, strings.NewReader(string(body)))
			request.Header.Set("X-Satellite-Node", "component-us")
			request.Header.Set("X-Satellite-Time", stamp)
			request.Header.Set("X-Satellite-Nonce", nonce)
			request.Header.Set("X-Satellite-Authorization", service.SatelliteSyncSignature(secret, "admission", "component-us", stamp, nonce, nil))
			// The component fence must not replace either signature check.
			request.Header.Set("X-Satellite-Signature", strings.Repeat("0", 64))
			response := httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			assert.Equal(t, http.StatusUnauthorized, response.Code)
			request = httptest.NewRequest(http.MethodPost, service.SatelliteSyncPath, strings.NewReader(string(body)))
			request.Header.Set("X-Satellite-Node", "component-us")
			request.Header.Set("X-Satellite-Time", stamp)
			request.Header.Set("X-Satellite-Nonce", nonce)
			request.Header.Set("X-Satellite-Authorization", service.SatelliteSyncSignature(secret, "admission", "component-us", stamp, nonce, nil))
			request.Header.Set("X-Satellite-Signature", service.SatelliteSyncSignature(secret, "request", "component-us", stamp, nonce, body))
			response = httptest.NewRecorder()
			engine.ServeHTTP(response, request)
			assert.Equal(t, test.expected, response.Code, response.Body.String())
			assert.NotContains(t, response.Body.String(), secret)
			if test.mode == "heartbeat" {
				var stored model.SystemInstance
				require.NoError(t, model.DB.First(&stored, "node_name = ?", "component-us").Error)
				var received service.SystemInstanceInfo
				require.NoError(t, common.UnmarshalJsonStr(stored.Info, &received))
				assert.Equal(t, payload.Instance.Components, received.Components)
				before := stored.Info
				payload.Instance.Extra = map[string]any{"synthetic-padding": strings.Repeat("x", 80<<10)}
				oversized, err := common.Marshal(payload)
				require.NoError(t, err)
				require.Greater(t, len(oversized), 80<<10)
				nonce = fmt.Sprintf("%048x", 1000+index)
				request = httptest.NewRequest(http.MethodPost, service.SatelliteSyncPath, strings.NewReader(string(oversized)))
				request.Header.Set("X-Satellite-Node", "component-us")
				request.Header.Set("X-Satellite-Time", stamp)
				request.Header.Set("X-Satellite-Nonce", nonce)
				request.Header.Set("X-Satellite-Authorization", service.SatelliteSyncSignature(secret, "admission", "component-us", stamp, nonce, nil))
				request.Header.Set("X-Satellite-Signature", service.SatelliteSyncSignature(secret, "request", "component-us", stamp, nonce, oversized))
				response = httptest.NewRecorder()
				engine.ServeHTTP(response, request)
				assert.Equal(t, http.StatusBadRequest, response.Code)
				require.NoError(t, model.DB.First(&stored, "node_name = ?", "component-us").Error)
				assert.Equal(t, before, stored.Info, "oversized heartbeat does not replace the valid stored summary")
			}
		})
	}
}

func TestComponentWebFallbackKeepsPluginOwnership(t *testing.T) {
	setupDashboardTestDB(t)
	for _, test := range []struct {
		component, enabled string
		want               bool
	}{
		{"gateway", "", false}, {"gateway", "false", false}, {"gateway", "true", true},
		{"management", "true", false}, {"jobs", "true", false}, {"trace", "true", false},
	} {
		t.Run(test.component+"/"+test.enabled, func(t *testing.T) {
			t.Setenv("WEB_ACCEL_REDIRECT", test.enabled)
			engine := componentTestRouter(t, test.component)
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				for _, target := range []string{"/console", "/login?next=%2Fconsole%3Fa%3D1", "/assets/main.js?v=1"} {
					response := performPluginRequest(engine, method, target)
					if test.want {
						assert.Equal(t, http.StatusOK, response.Code)
						assert.Equal(t, "/__component_web"+target, response.Header().Get("X-Accel-Redirect"))
						assert.Empty(t, response.Body.String())
					} else {
						assert.Equal(t, http.StatusNotFound, response.Code)
						assert.Empty(t, response.Header().Get("X-Accel-Redirect"))
					}
				}
			}
			for _, target := range []string{"/api/does-not-exist", "/v1/does-not-exist", "/internal/does-not-exist"} {
				response := performPluginRequest(engine, http.MethodGet, target)
				assert.Equal(t, http.StatusNotFound, response.Code)
				assert.Empty(t, response.Header().Get("X-Accel-Redirect"))
				assert.Contains(t, response.Body.String(), "invalid_request_error")
				assert.Contains(t, response.Header().Get("Cache-Control"), "no-store")
			}
			response := performPluginRequest(engine, http.MethodPost, "/console")
			assert.Equal(t, http.StatusNotFound, response.Code)
			assert.Empty(t, response.Header().Get("X-Accel-Redirect"))
			if !test.want {
				return
			}
			response = performPluginRequest(engine, http.MethodPost, "/vendor/component")
			assert.Equal(t, http.StatusUnauthorized, response.Code, "owned routes retain their real authentication")
			assert.Empty(t, response.Header().Get("X-Accel-Redirect"))
			response = performPluginRequest(engine, http.MethodGet, "/vendor/component")
			assert.Equal(t, http.StatusMethodNotAllowed, response.Code)
			assert.Empty(t, response.Header().Get("X-Accel-Redirect"))
			plugin := compileRouterPlugin(t, "component-web-owner", "1.0.0", `[
				{method:"GET", path:"/vendor/plugin.js", type:"dynamic"},
				{method:"GET", path:"/vendor/plugin-missing", type:"dynamic"}
			]`)
			handlers := testPluginRouteHandlers(func(c *gin.Context, _ *jsplugin.RoutingGeneration, _ jsplugin.RouteBinding) {
				c.Header("X-Plugin", "owned")
				if strings.Contains(c.Request.URL.Path, "missing") {
					c.Status(http.StatusNotFound)
					return
				}
				c.String(http.StatusOK, "plugin")
			})
			builder := newPluginGenerationBuilder(engine.Routes(), nil, handlers)
			require.NoError(t, jsplugin.DefaultRegistry.SetGenerationPreparer(builder.prepare))
			require.NoError(t, jsplugin.DefaultRegistry.ReplaceOverrides([]*jsplugin.LoadedPlugin{plugin}))
			for _, target := range []string{"/vendor/plugin.js", "/vendor/plugin-missing"} {
				response := performPluginRequest(engine, http.MethodGet, target)
				assert.Equal(t, "owned", response.Header().Get("X-Plugin"))
				assert.Empty(t, response.Header().Get("X-Accel-Redirect"), "a plugin response never falls through to the web service")
				if strings.Contains(target, "missing") {
					assert.Equal(t, http.StatusNotFound, response.Code)
					assert.Empty(t, response.Body.String())
				} else {
					assert.Equal(t, http.StatusOK, response.Code)
					assert.Equal(t, "plugin", response.Body.String())
				}
			}
		})
	}
}

func TestComponentStartupLoadsWithoutSeeding(t *testing.T) {
	setupDashboardTestDB(t)
	require.NoError(t, model.DB.AutoMigrate(&model.LoginEncryptionKey{}, &model.Setup{}, &model.AuthzRole{}, &model.CasbinRule{}))
	previous, previousMaster, previousSetup := common.AppComponent, common.IsMasterNode, constant.Setup
	t.Cleanup(func() {
		common.AppComponent, common.IsMasterNode, constant.Setup = previous, previousMaster, previousSetup
	})
	common.AppComponent, common.IsMasterNode = common.ComponentManagement, true
	require.Error(t, model.EnsureLegacyAccessTokenRetireAt(time.Now().Unix()))
	require.ErrorContains(t, model.InitPasswordEncryption(), "APP_COMPONENT=migrate")
	root := model.User{Username: "component-root", AffCode: "croot", Role: common.RoleRootUser, Status: common.UserStatusEnabled}
	require.NoError(t, model.DB.Create(&root).Error)
	model.CheckSetup()
	assert.True(t, constant.Setup)
	require.NoError(t, authz.Init(model.DB))
	for _, table := range []any{&model.Option{}, &model.LoginEncryptionKey{}, &model.Setup{}, &model.AuthzRole{}, &model.CasbinRule{}} {
		var count int64
		require.NoError(t, model.DB.Model(table).Count(&count).Error)
		assert.Zero(t, count, "%T must not be seeded by management", table)
	}
	common.AppComponent = common.ComponentMigrate
	require.NoError(t, model.EnsureLegacyAccessTokenRetireAt(time.Now().Unix()))
	require.NoError(t, model.InitPasswordEncryption())
	model.CheckSetup()
	require.NoError(t, authz.Init(model.DB))
	var beforeOptions []model.Option
	var beforeKeys []model.LoginEncryptionKey
	var beforeRoles []model.AuthzRole
	var beforeRules []model.CasbinRule
	require.NoError(t, model.DB.Order("key").Find(&beforeOptions).Error)
	require.NoError(t, model.DB.Find(&beforeKeys).Error)
	require.NoError(t, model.DB.Find(&beforeRoles).Error)
	require.NoError(t, model.DB.Order("id").Find(&beforeRules).Error)
	common.AppComponent = common.ComponentManagement
	require.NoError(t, model.EnsureLegacyAccessTokenRetireAt(time.Now().Add(24*time.Hour).Unix()))
	require.NoError(t, model.InitPasswordEncryption())
	require.NoError(t, authz.Init(model.DB))
	var afterOptions []model.Option
	var afterKeys []model.LoginEncryptionKey
	var afterRoles []model.AuthzRole
	var afterRules []model.CasbinRule
	require.NoError(t, model.DB.Order("key").Find(&afterOptions).Error)
	require.NoError(t, model.DB.Find(&afterKeys).Error)
	require.NoError(t, model.DB.Find(&afterRoles).Error)
	require.NoError(t, model.DB.Order("id").Find(&afterRules).Error)
	assert.Equal(t, beforeOptions, afterOptions)
	assert.Equal(t, beforeKeys, afterKeys)
	assert.Equal(t, beforeRoles, afterRoles)
	assert.Equal(t, beforeRules, afterRules)
}
