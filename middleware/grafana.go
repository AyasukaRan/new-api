package middleware

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
)

// GrafanaAuth validates every resource against the originating dashboard
// session. Neither a forged proxy header nor a Grafana login can bypass it.
func GrafanaAuth() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Header("X-Frame-Options", "SAMEORIGIN")
		c.Header("Content-Security-Policy", "frame-ancestors 'self'")
		if c.GetHeader("Sec-Fetch-Site") == "cross-site" || strings.EqualFold(c.GetHeader("Upgrade"), "websocket") {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			origins := c.Request.Header.Values("Origin")
			if len(origins) != 1 {
				c.AbortWithStatus(http.StatusForbidden)
				return
			}
			origin, err := url.Parse(origins[0])
			if err != nil || origin.User != nil || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" ||
				(origin.Scheme != "http" && origin.Scheme != "https") || !strings.EqualFold(origin.Host, c.Request.Host) ||
				((c.Request.TLS != nil || common.SessionCookieSecure) && origin.Scheme != "https") || c.GetHeader("Sec-Fetch-Site") == "same-site" {
				c.AbortWithStatus(http.StatusForbidden)
				return
			}
		}
		var raw string
		count := 0
		for _, cookie := range c.Request.Cookies() {
			if cookie.Name == service.GrafanaCookieName {
				raw, count = cookie.Value, count+1
			}
		}
		if count != 1 {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		user, identity, err := service.ValidateGrafanaSession(raw)
		if err != nil {
			c.AbortWithStatus(http.StatusUnauthorized)
			return
		}
		setDashboardAuthContext(c, user, identity, false)
		// Chart queries use POST but are read-only. Do not turn each 5-second
		// panel refresh into an audit record; dashboard edits remain audited.
		var writer *auditResponseWriter
		if c.Request.Method != http.MethodPost || c.Request.URL.Path != "/grafana/api/ds/query" {
			writer = beginAdminAudit(c)
		}
		c.Next()
		finishAdminAudit(c, writer)
	}
}
