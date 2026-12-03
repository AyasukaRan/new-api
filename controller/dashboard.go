package controller

import (
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

func GetDashboard(c *gin.Context) {
	state, err := model.GetDashboard()
	if err != nil {
		common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Failed to load"))
		return
	}
	if c.GetInt("role") < common.RoleRootUser && model.DashboardRequiresRoot(state.Dashboard) {
		common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("You do not have permission to perform this action."))
		return
	}
	common.ApiSuccess(c, state)
}

func SaveDashboard(c *gin.Context) {
	if common.GetEnvOrDefaultBool("DASHBOARD_CONFIG_READ_ONLY", false) {
		common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Please try again later."), nil)
		return
	}
	mediaType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || mediaType != "application/json" {
		common.ApiErrorStatus(c, http.StatusUnsupportedMediaType, common.NewMessage("Invalid parameters"))
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, model.DashboardMaxBytes))
	if err != nil {
		var oversized *http.MaxBytesError
		if errors.As(err, &oversized) {
			common.ApiErrorStatus(c, http.StatusRequestEntityTooLarge, common.NewMessage("Invalid parameters"))
		} else {
			common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		}
		return
	}
	var request struct {
		Revision  *int64                   `json:"revision"`
		Dashboard *model.DashboardDocument `json:"dashboard"`
	}
	if common.Unmarshal(body, &request) != nil || request.Revision == nil || request.Dashboard == nil || model.ValidateDashboard(request.Dashboard) != nil {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
		return
	}
	if c.GetInt("role") < common.RoleRootUser {
		current, err := model.GetDashboard()
		if err != nil {
			common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Failed to load"))
			return
		}
		if model.DashboardRequiresRoot(request.Dashboard) || model.DashboardRequiresRoot(current.Dashboard) {
			common.ApiErrorStatus(c, http.StatusForbidden, common.NewMessage("You do not have permission to perform this action."))
			return
		}
		// Check the same revision whose permissions were inspected. The model CAS
		// also rejects a Root update racing with this authorization read.
		if current.Revision != *request.Revision {
			common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Failed to save configuration"), gin.H{"code": "dashboard_revision_conflict"})
			return
		}
	}
	state, err := model.SaveDashboard(*request.Revision, request.Dashboard, c.GetInt("id"))
	switch {
	case errors.Is(err, model.ErrDashboardQueryLimit):
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Dashboard query limit exceeded. Reduce the time range, panels, or distinct filters and groups."), gin.H{"code": "dashboard_query_limit", "max_combinations": model.DashboardMaxQueryCombinations})
	case errors.Is(err, model.ErrDashboardConflict):
		common.ApiErrorStatus(c, http.StatusConflict, common.NewMessage("Failed to save configuration"), gin.H{"code": "dashboard_revision_conflict"})
	case errors.Is(err, model.ErrDashboardInvalid):
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Invalid parameters"))
	case err != nil:
		common.ApiErrorStatus(c, http.StatusServiceUnavailable, common.NewMessage("Failed to save configuration"))
	default:
		common.ApiSuccess(c, state)
	}
}
