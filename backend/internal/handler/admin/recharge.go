package admin

import (
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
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
