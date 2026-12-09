package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sublink/models"
	"sublink/services/decoy"
	"sublink/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type decoyRuleInput struct {
	Name                 *string   `json:"name"`
	Enabled              *bool     `json:"enabled"`
	Priority             *int      `json:"priority"`
	ScopeType            *string   `json:"scopeType"`
	SubscriptionID       *int      `json:"subscriptionId"`
	ShareID              *int      `json:"shareId"`
	MatchType            *string   `json:"matchType"`
	IPList               *string   `json:"ipList"`
	ExcludeIPList        *string   `json:"excludeIpList"`
	NonChinaOnly         *bool     `json:"nonChinaOnly"`
	BareUAs              *string   `json:"bareUAs"`
	MinHitCount          *int      `json:"minHitCount"`
	TargetType           *string   `json:"targetType"`
	TargetGroups         *[]string `json:"targetGroups"`
	TargetSubscriptionID *int      `json:"targetSubscriptionId"`
	UpdateIntervalHours  *int      `json:"updateIntervalHours"`
	Remark               *string   `json:"remark"`
}

func applyDecoyRuleInput(rule *models.DecoyRule, in decoyRuleInput) {
	if in.Name != nil {
		rule.Name = *in.Name
	}
	if in.Enabled != nil {
		rule.Enabled = *in.Enabled
	}
	if in.Priority != nil {
		rule.Priority = *in.Priority
	}
	if in.ScopeType != nil {
		rule.ScopeType = *in.ScopeType
	}
	if in.SubscriptionID != nil {
		rule.SubscriptionID = *in.SubscriptionID
	}
	if in.ShareID != nil {
		rule.ShareID = *in.ShareID
	}
	if in.MatchType != nil {
		rule.MatchType = *in.MatchType
	}
	if in.IPList != nil {
		rule.IPList = *in.IPList
	}
	if in.ExcludeIPList != nil {
		rule.ExcludeIPList = *in.ExcludeIPList
	}
	if in.NonChinaOnly != nil {
		rule.NonChinaOnly = *in.NonChinaOnly
	}
	if in.BareUAs != nil {
		rule.BareUAs = *in.BareUAs
	}
	if in.MinHitCount != nil {
		rule.MinHitCount = *in.MinHitCount
	}
	if in.TargetType != nil {
		rule.TargetType = *in.TargetType
	}
	if in.TargetGroups != nil {
		groups := make([]string, len(*in.TargetGroups))
		copy(groups, *in.TargetGroups)
		rule.TargetGroups = groups
	}
	if in.TargetSubscriptionID != nil {
		rule.TargetSubscriptionID = *in.TargetSubscriptionID
	}
	if in.UpdateIntervalHours != nil {
		rule.UpdateIntervalHours = *in.UpdateIntervalHours
	}
	if in.Remark != nil {
		rule.Remark = *in.Remark
	}
}

func validateDecoyRuleReferences(rule *models.DecoyRule) error {
	if rule == nil {
		return errors.New("规则不能为空")
	}
	scopeType := strings.ToLower(strings.TrimSpace(rule.ScopeType))
	if scopeType == "" {
		scopeType = models.DecoyScopeAll
	}
	switch scopeType {
	case models.DecoyScopeSubscription:
		if rule.SubscriptionID > 0 {
			if sub, err := models.GetSubcriptionByID(rule.SubscriptionID); err != nil || sub == nil {
				return errors.New("作用域指定的订阅不存在")
			}
		}
	case models.DecoyScopeShare:
		if rule.ShareID > 0 {
			share, err := models.GetSubscriptionShareByID(rule.ShareID)
			if err != nil || share == nil {
				return errors.New("作用域指定的分享链接不存在")
			}
			if rule.SubscriptionID <= 0 {
				rule.SubscriptionID = share.SubscriptionID
			}
		}
	}

	targetType := strings.ToLower(strings.TrimSpace(rule.TargetType))
	if targetType == models.DecoyTargetSubscription && rule.TargetSubscriptionID > 0 {
		if sub, err := models.GetSubcriptionByID(rule.TargetSubscriptionID); err != nil || sub == nil {
			return errors.New("投喂目标订阅不存在")
		}
	}
	return nil
}

func parseDecoyRuleID(c *gin.Context) (int, bool) {
	id, err := strconv.Atoi(strings.TrimSpace(c.Param("id")))
	if err != nil || id <= 0 {
		utils.FailWithCode(c, http.StatusBadRequest, "无效的规则 ID")
		return 0, false
	}
	return id, true
}

// DecoyRuleList 获取全部诱饵分流规则（按 priority ASC, id ASC 排序）。
func DecoyRuleList(c *gin.Context) {
	rules := models.ListDecoyRules()
	if rules == nil {
		rules = []models.DecoyRule{}
	}
	utils.OkDetailed(c, "获取成功", rules)
}

// DecoyRuleCreate 创建新的诱饵分流规则。
func DecoyRuleCreate(c *gin.Context) {
	var in decoyRuleInput
	if err := c.ShouldBindJSON(&in); err != nil {
		utils.FailWithCode(c, http.StatusBadRequest, "参数格式错误")
		return
	}
	rule := &models.DecoyRule{
		Enabled:             true,
		Priority:            100,
		ScopeType:           models.DecoyScopeAll,
		UpdateIntervalHours: models.DefaultDecoyUpdateIntervalHours,
		TargetGroups:        []string{},
	}
	applyDecoyRuleInput(rule, in)
	if err := validateDecoyRuleReferences(rule); err != nil {
		utils.FailWithCode(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := rule.Create(); err != nil {
		utils.FailWithCode(c, http.StatusBadRequest, err.Error())
		return
	}
	utils.OkDetailed(c, "创建成功", rule)
}

// DecoyRuleUpdate 更新诱饵分流规则，支持全量编辑或仅切换 enabled 等局部字段。
func DecoyRuleUpdate(c *gin.Context) {
	id, ok := parseDecoyRuleID(c)
	if !ok {
		return
	}
	existing, err := models.GetDecoyRuleByID(id)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			utils.FailWithCode(c, http.StatusNotFound, "诱饵规则不存在")
			return
		}
		utils.FailWithMsg(c, "查询诱饵规则失败: "+err.Error())
		return
	}
	var in decoyRuleInput
	if err := c.ShouldBindJSON(&in); err != nil {
		utils.FailWithCode(c, http.StatusBadRequest, "参数格式错误")
		return
	}
	applyDecoyRuleInput(existing, in)
	existing.ID = id
	if err := validateDecoyRuleReferences(existing); err != nil {
		utils.FailWithCode(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := existing.Update(); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			utils.FailWithCode(c, http.StatusNotFound, "诱饵规则不存在")
			return
		}
		utils.FailWithCode(c, http.StatusBadRequest, err.Error())
		return
	}
	utils.OkDetailed(c, "更新成功", existing)
}

// DecoyRuleDelete 删除诱饵分流规则。
func DecoyRuleDelete(c *gin.Context) {
	id, ok := parseDecoyRuleID(c)
	if !ok {
		return
	}
	rule := &models.DecoyRule{ID: id}
	if err := rule.Delete(); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			utils.FailWithCode(c, http.StatusNotFound, "诱饵规则不存在")
			return
		}
		utils.FailWithMsg(c, "删除诱饵规则失败: "+err.Error())
		return
	}
	utils.OkWithMsg(c, "删除成功")
}

// DecoyOptions 返回可选节点分组、订阅及默认裸程序 UA 列表。
func DecoyOptions(c *gin.Context) {
	utils.OkDetailed(c, "获取成功", decoy.ListTargetOptions())
}

// DecoyQuickAssign 访问日志一键将指定 IP 加入已有诱饵规则或创建新定向投喂规则。
func DecoyQuickAssign(c *gin.Context) {
	var in decoy.QuickAssignInput
	if err := c.ShouldBindJSON(&in); err != nil {
		utils.FailWithCode(c, http.StatusBadRequest, "参数格式错误")
		return
	}
	mode := strings.ToLower(strings.TrimSpace(in.Mode))
	isNewRule := mode == decoy.QuickAssignModeNewRule || (mode == "" && in.RuleID <= 0)
	if isNewRule && strings.EqualFold(strings.TrimSpace(in.TargetType), models.DecoyTargetSubscription) && in.TargetSubscriptionID > 0 {
		if sub, err := models.GetSubcriptionByID(in.TargetSubscriptionID); err != nil || sub == nil {
			utils.FailWithCode(c, http.StatusBadRequest, "投喂目标订阅不存在")
			return
		}
	}
	rule, err := decoy.QuickAssignIP(in)
	if err != nil {
		utils.FailWithCode(c, http.StatusBadRequest, err.Error())
		return
	}
	utils.OkDetailed(c, "投喂配置成功", rule)
}

// DecoyQuickRemove 访问日志一键移除指定 IP 命中的 ip_cidr 规则，并反馈是否仍命中自动爬虫规则。
func DecoyQuickRemove(c *gin.Context) {
	var in decoy.QuickRemoveInput
	if err := c.ShouldBindJSON(&in); err != nil {
		utils.FailWithCode(c, http.StatusBadRequest, "参数格式错误")
		return
	}
	res, err := decoy.QuickRemoveIP(in)
	if err != nil {
		utils.FailWithCode(c, http.StatusBadRequest, err.Error())
		return
	}
	utils.OkDetailed(c, "已恢复正常", res)
}

// DecoyQuickExclude 访问日志一键将指定 IP 加入规则排除白名单，并同步清理日志诱饵标记。
func DecoyQuickExclude(c *gin.Context) {
	var in decoy.QuickExcludeInput
	if err := c.ShouldBindJSON(&in); err != nil {
		utils.FailWithCode(c, http.StatusBadRequest, "参数格式错误")
		return
	}
	res, err := decoy.QuickExcludeIP(in)
	if err != nil {
		utils.FailWithCode(c, http.StatusBadRequest, err.Error())
		return
	}
	utils.OkDetailed(c, "已加入白名单放行", res)
}

// DecoyQuickUnexclude 访问日志一键将指定 IP 从规则排除白名单中移除。
func DecoyQuickUnexclude(c *gin.Context) {
	var in decoy.QuickUnexcludeInput
	if err := c.ShouldBindJSON(&in); err != nil {
		utils.FailWithCode(c, http.StatusBadRequest, "参数格式错误")
		return
	}
	res, err := decoy.QuickUnexcludeIP(in)
	if err != nil {
		utils.FailWithCode(c, http.StatusBadRequest, err.Error())
		return
	}
	utils.OkDetailed(c, "已取消白名单放行", res)
}
