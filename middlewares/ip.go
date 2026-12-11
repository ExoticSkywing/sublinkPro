package middlewares

import (
	"strings"
	"sublink/models"
	"sublink/services/geoip"
	"sublink/utils"
	"time"

	"github.com/gin-gonic/gin"
)

func GetIp(c *gin.Context) {
	c.Next()
	func() {
		if c.IsAborted() {
			return
		}
		subnameVal, exists := c.Get("subname")
		if !exists {
			return
		}
		subname, ok := subnameVal.(string)
		subname = strings.TrimSpace(subname)
		if !ok || subname == "" {
			return
		}
		shareIDVal, _ := c.Get("shareID")

		ip := c.ClientIP()
		ua := c.GetHeader("User-Agent")
		clientName := utils.ParseClientFromUA(ua)

		// Get location from local GeoIP database
		addr, err := geoip.GetLocation(ip)
		if err != nil {
			utils.Error("Failed to get location for IP %s: %v", ip, err)
			addr = "Unknown"
		}

		var sub models.Subcription
		sub.Name = subname
		err = sub.Find()
		if err != nil {
			utils.Error("查找订阅失败: %s", err.Error())
			return
		}

		// 获取shareID
		var shareID int
		if sid, ok := shareIDVal.(int); ok {
			shareID = sid
		}

		// 获取本次请求的诱饵分流上下文（正常未命中时显式归零/清空，确保日志实时反映最新投喂态）
		decoyRuleID := 0
		if rawID, ok := c.Get("decoyRuleID"); ok {
			if id, ok := rawID.(int); ok && id > 0 {
				decoyRuleID = id
			}
		}
		decoyLabel := ""
		if rawLabel, ok := c.Get("decoyLabel"); ok {
			if label, ok := rawLabel.(string); ok {
				decoyLabel = label
			}
		}

		var iplog models.SubLogs
		iplog.IP = ip

		// 使用 FindByShare 精确查找
		err = iplog.FindByShare(sub.ID, shareID)
		// 如果没有找到记录
		if err != nil {
			iplog.Addr = addr
			iplog.SubcriptionID = sub.ID
			iplog.ShareID = shareID
			iplog.Date = time.Now().Format("2006-01-02 15:04:05")
			iplog.UA = ua
			iplog.Client = clientName
			iplog.Count = 1
			iplog.DecoyRuleID = decoyRuleID
			iplog.DecoyLabel = decoyLabel
			err = iplog.Add()
			if err != nil {
				utils.Error("Failed to add new IP log: %v", err)
				return
			}
		} else {
			// 更新访问次数
			iplog.Count++
			iplog.Addr = addr
			iplog.Date = time.Now().Format("2006-01-02 15:04:05")
			if ua != "" {
				iplog.UA = ua
				iplog.Client = clientName
			}
			iplog.DecoyRuleID = decoyRuleID
			iplog.DecoyLabel = decoyLabel
			err = iplog.Update()
			if err != nil {
				utils.Error("更新IP日志失败: %s", err.Error())
				return
			}
		}
	}()

}
