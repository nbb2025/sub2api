package handler

import (
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *PaymentHandler) RechargeOverview(c *gin.Context) {
	u, ok := requireAuth(c)
	if !ok {
		return
	}
	c.Header("Cache-Control", "private, no-store")
	overview, err := h.paymentService.RechargeOverview(c.Request.Context(), u.UserID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, overview)
}

func (h *PaymentHandler) PublicRechargeTeam(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	team, err := h.paymentService.PublicRechargeTeam(c.Request.Context(), c.Param("code"))
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, team)
}

func (h *PaymentHandler) OpenRechargeCard(c *gin.Context) {
	u, ok := requireAuth(c)
	if !ok {
		return
	}
	c.Header("Cache-Control", "private, no-store")
	order, err := strconv.ParseInt(c.Param("order"), 10, 64)
	if err != nil || order < 1 {
		response.BadRequest(c, "无效的订单号")
		return
	}
	code, err := h.paymentService.OpenRechargeCard(c.Request.Context(), u.UserID, order)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"code": code})
}

func (h *PaymentHandler) ShareRechargeTeam(c *gin.Context) {
	u, ok := requireAuth(c)
	if !ok {
		return
	}
	c.Header("Cache-Control", "private, no-store")
	link, err := h.paymentService.ShareRechargeTeam(c.Request.Context(), u.UserID, c.Param("code"))
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"url": link})
}

func (h *PaymentHandler) Plaza(c *gin.Context) {
	u, ok := requireAuth(c)
	if !ok {
		return
	}
	campaign, _ := strconv.ParseInt(c.Param("campaign"), 10, 64)
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	c.Header("Cache-Control", "private, no-store")
	data, err := h.paymentService.RechargePlaza(c.Request.Context(), u.UserID, campaign, page)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	more := len(data) > 12
	if more {
		data = data[:12]
	}
	response.Success(c, gin.H{"items": data, "more": more})
}
func (h *PaymentHandler) TeamListing(c *gin.Context) {
	u, ok := requireAuth(c)
	if !ok {
		return
	}
	campaign, _ := strconv.ParseInt(c.Param("campaign"), 10, 64)
	var req service.TeamEdit
	if c.ShouldBindJSON(&req) != nil {
		response.BadRequest(c, "请检查拼团设置")
		return
	}
	if err := h.paymentService.EditRechargeTeam(c.Request.Context(), campaign, u.UserID, c.Param("team"), false, req); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"ok": true})
}
