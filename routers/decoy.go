package routers

import (
	"sublink/api"
	"sublink/middlewares"

	"github.com/gin-gonic/gin"
)

// Decoy 注册传统分享订阅的定向诱饵分流 / 影子投喂管理路由。
func Decoy(r *gin.Engine) {
	decoyGroup := r.Group("/api/v1/decoy")
	decoyGroup.Use(middlewares.AuthToken)
	{
		decoyGroup.GET("/rules", api.DecoyRuleList)
		decoyGroup.POST("/rules", api.DecoyRuleCreate)
		decoyGroup.PUT("/rules/:id", api.DecoyRuleUpdate)
		decoyGroup.DELETE("/rules/:id", api.DecoyRuleDelete)
		decoyGroup.GET("/options", api.DecoyOptions)
		decoyGroup.POST("/quick-assign", api.DecoyQuickAssign)
		decoyGroup.POST("/quick-remove", api.DecoyQuickRemove)
		decoyGroup.POST("/quick-exclude", api.DecoyQuickExclude)
		decoyGroup.POST("/quick-unexclude", api.DecoyQuickUnexclude)
	}
}
