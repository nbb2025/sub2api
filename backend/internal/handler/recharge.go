package handler

import (
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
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
