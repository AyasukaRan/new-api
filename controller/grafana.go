package controller

import (
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

func grafanaTarget() *url.URL {
	u, err := url.Parse(strings.TrimSpace(os.Getenv("GRAFANA_UPSTREAM_URL")))
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") || (!net.ParseIP(u.Hostname()).IsLoopback() && u.Hostname() != "new-api-ran-grafana") || u.Port() == "" {
		return nil
	}
	return u
}

func CreateGrafanaSession(c *gin.Context) {
	if grafanaTarget() == nil {
		common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Service unavailable"))
		return
	}
	identity, ok := middleware.GetSessionAuthIdentity(c)
	if !ok || c.GetInt("role") < common.RoleAdminUser {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("Unauthorized, insufficient privileges"))
		return
	}
	raw, expiresAt, err := service.IssueGrafanaSession(identity)
	if err != nil {
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	http.SetCookie(c.Writer, &http.Cookie{
		Name: service.GrafanaCookieName, Value: raw, Path: "/grafana/", HttpOnly: true,
		Secure: common.SessionCookieSecure || c.Request.TLS != nil, SameSite: http.SameSiteStrictMode,
		MaxAge: int(service.AccessTokenTTL.Seconds()), Expires: time.Unix(expiresAt, 0),
	})
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"success": true, "data": gin.H{"url": "/grafana/d/new-api-gateway/gateway", "expires_at": expiresAt}})
}

func ProxyGrafana(c *gin.Context) {
	target := grafanaTarget()
	if target == nil {
		c.AbortWithStatus(http.StatusServiceUnavailable)
		return
	}
	userID := c.GetInt("id")
	if userID <= 0 || c.GetInt("role") < common.RoleAdminUser {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	proxy := httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			// Grafana's own CSRF checks compare Origin with the public Host.
			// The network destination remains the fixed internal target above.
			r.Out.Host = r.In.Host
			r.SetXForwarded()
			// No dashboard credentials or client-provided proxy identity reach
			// Grafana. Stable IDs also survive display-name/username changes.
			for name := range r.Out.Header {
				if strings.HasPrefix(strings.ToLower(name), "x-webauth-") {
					r.Out.Header.Del(name)
				}
			}
			r.Out.Header.Del("Authorization")
			r.Out.Header.Del("Cookie")
			r.Out.Header.Set("X-WEBAUTH-USER", "new-api-"+strconv.Itoa(userID))
			r.Out.Header.Set("X-WEBAUTH-ROLE", "Editor")
		},
		ModifyResponse: func(r *http.Response) error {
			r.Header.Del("Set-Cookie")
			r.Header.Set("Cache-Control", "no-store")
			r.Header.Set("X-Frame-Options", "SAMEORIGIN")
			r.Header.Set("Content-Security-Policy", "frame-ancestors 'self'")
			if location, err := url.Parse(r.Header.Get("Location")); err == nil && strings.HasPrefix(location.Path, "/grafana/") {
				location.Scheme, location.Host, location.User = "", "", nil
				r.Header.Set("Location", location.String())
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, "Service unavailable", http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(c.Writer, c.Request)
}
