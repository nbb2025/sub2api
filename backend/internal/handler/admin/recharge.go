package admin

import (
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *PaymentHandler) Campaigns(c *gin.Context) {
	list, err := h.paymentService.AdminCampaigns(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, list)
}

func (h *PaymentHandler) CreateCampaign(c *gin.Context) {
	var rules service.RechargeCampaign
	if err := c.ShouldBindJSON(&rules); err != nil {
		response.BadRequest(c, "Invalid campaign")
		return
	}
	id, err := h.paymentService.CreateCampaign(c.Request.Context(), rules)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"id": id})
}

func (h *PaymentHandler) EditCampaign(c *gin.Context) {
	actor, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "请重新登录")
		return
	}
	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	var change service.RechargeCampaignEdit
	if c.ShouldBindJSON(&change) != nil {
		response.BadRequest(c, "请检查活动设置")
		return
	}
	if err := h.paymentService.EditCampaign(c.Request.Context(), id, actor.UserID, change); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"ok": true})
}

func (h *PaymentHandler) SetCampaignEnabled(c *gin.Context) {
	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	var body struct {
		Enabled *bool `json:"enabled" binding:"required"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		response.BadRequest(c, "Missing enabled")
		return
	}
	if err := h.paymentService.EnableCampaign(c.Request.Context(), id, *body.Enabled); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"enabled": *body.Enabled})
}

func (h *PaymentHandler) CampaignRewards(c *gin.Context) {
	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	c.Header("Cache-Control", "private, no-store")
	result, err := h.paymentService.AdminRechargeRewards(c.Request.Context(), id, c.Query("cursor"), c.Query("q"))
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, result)
}

func (h *PaymentHandler) AdminTeams(c *gin.Context) {
	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	if id <= 0 {
		response.BadRequest(c, "Invalid campaign id")
		return
	}
	h.listAdminTeams(c, id)
}

func (h *PaymentHandler) AllAdminTeams(c *gin.Context) { h.listAdminTeams(c, 0) }

func (h *PaymentHandler) listAdminTeams(c *gin.Context, id int64) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	c.Header("Cache-Control", "private, no-store")
	data, err := h.paymentService.AdminTeams(c.Request.Context(), id, c.Query("state"), c.Query("q"), c.Query("listing"), page)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, data)
}
func (h *PaymentHandler) EditTeam(c *gin.Context) {
	actor, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "请重新登录")
		return
	}
	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	var req service.TeamEdit
	if c.ShouldBindJSON(&req) != nil {
		response.BadRequest(c, "请检查拼团设置")
		return
	}
	if err := h.paymentService.EditRechargeTeam(c.Request.Context(), id, actor.UserID, c.Param("team"), true, req); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"ok": true})
}
func (h *PaymentHandler) SetPlaza(c *gin.Context) {
	actor, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "请重新登录")
		return
	}
	id, ok := parseIDParam(c, "id")
	if !ok {
		return
	}
	var req struct {
		Enabled *bool `json:"enabled" binding:"required"`
	}
	if c.ShouldBindJSON(&req) != nil {
		response.BadRequest(c, "请选择广场状态")
		return
	}
	if err := h.paymentService.SetCampaignPlaza(c.Request.Context(), id, actor.UserID, *req.Enabled); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"enabled": *req.Enabled})
}
