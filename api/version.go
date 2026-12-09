package api

import (
	"net"
	"net/http"
	"strings"
	"sublink/config"
	"sublink/middlewares"
	"sublink/models"
	"sublink/utils"

	"github.com/gin-gonic/gin"
)

// isLoopbackDirectRequest 仅当 TCP 对端本身为回环地址且未携带反代转发头时返回 true，
// 确保容器本地 healthcheck (127.0.0.1 / ::1) 放行，同时阻止外部通过伪造 X-Real-IP 绕过。
func isLoopbackDirectRequest(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	if strings.TrimSpace(c.GetHeader("X-Forwarded-For")) != "" || strings.TrimSpace(c.GetHeader("X-Real-IP")) != "" {
		return false
	}
	host := strings.TrimSpace(c.Request.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// hasValidAdminJWT 校验请求是否携带有效且未失效的管理员 JWT。
func hasValidAdminJWT(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	token := strings.TrimSpace(c.GetHeader("Authorization"))
	if token == "" {
		token = strings.TrimSpace(c.Query("token"))
	}
	if token == "" {
		return false
	}
	if len(token) >= 7 && strings.EqualFold(token[:7], "bearer ") {
		token = strings.TrimSpace(token[7:])
	}
	if len(strings.Split(token, ".")) != 3 {
		return false
	}
	claims, err := middlewares.ParseToken(token)
	if err != nil || claims == nil {
		return false
	}
	return models.VerifyCredentialSign(claims.Username, claims.CredentialSign)
}

// GetVersion 返回当前版本号和启用的功能列表；
// 仅对本地回环健康检查或携带有效管理员 JWT 的请求放行，外部未鉴权探测统一返回 404。
func GetVersion(version string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !isLoopbackDirectRequest(c) && !hasValidAdminJWT(c) {
			c.Header("X-Robots-Tag", RobotsNoIndexHeader)
			c.Header("Cache-Control", "no-store")
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		utils.OkDetailed(c, "获取版本成功", gin.H{
			"version":  version,
			"features": config.GetEnabledFeatures(),
		})
	}
}
