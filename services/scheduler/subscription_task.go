package scheduler

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sublink/models"
	"sublink/node"
	"sublink/services/notifications"
	"sublink/utils"
	"time"
)

var (
	// pullRetryDelay 上游订阅首次拉取失败后自动重试一次的等待时长（单测可覆写以加速执行）
	pullRetryDelay = 3 * time.Second
	// loadClashConfigFromURLWithReporter 订阅拉取函数钩子（单测可覆写以隔离网络）
	loadClashConfigFromURLWithReporter = node.LoadClashConfigFromURLWithReporter
)

// ExecuteSubscriptionTask 执行订阅任务的具体业务逻辑
func ExecuteSubscriptionTask(id int, url string, subName string) {
	ExecuteSubscriptionTaskWithTrigger(id, url, subName, models.TaskTriggerScheduled)
}

// ExecuteSubscriptionTaskWithTrigger 执行订阅任务（带触发类型）
func ExecuteSubscriptionTaskWithTrigger(id int, url string, subName string, trigger models.TaskTrigger) {
	utils.Info("执行自动获取订阅任务 - ID: %d, Name: %s, URL: %s, Trigger: %s", id, subName, url, trigger)

	// 获取最新的机场配置，以便使用最新的代理设置
	var downloadWithProxy bool
	var proxyLink string
	var userAgent string
	var requestHeaders models.AirportRequestHeaders
	var fetchUsageInfo bool
	var skipTLSVerify bool

	airport, err := models.GetAirportByID(id)
	if err != nil {
		utils.Warn("获取机场配置失败 ID: %d, 使用默认设置: %v", id, err)
	} else {
		downloadWithProxy = airport.DownloadWithProxy
		proxyLink = airport.ProxyLink
		userAgent = airport.UserAgent
		requestHeaders = airport.RequestHeaders
		fetchUsageInfo = airport.FetchUsageInfo
		skipTLSVerify = airport.SkipTLSVerify
	}

	// 创建 TaskManager 任务和报告器
	tm := getTaskManager()
	task, ctx, createErr := tm.CreateTask(models.TaskTypeSubUpdate, subName, trigger, 0)

	var reporter node.TaskReporter
	if createErr != nil {
		utils.Warn("创建订阅更新任务失败: %v，将使用降级模式", createErr)
		reporter = nil             // 使用 nil，将在 sub.go 中降级为 NoOpTaskReporter
		ctx = context.Background() // 降级情况下使用 Background context
	} else {
		reporter = NewTaskManagerReporter(tm, task.ID)

		// 添加全局 panic 保护
		defer func() {
			if r := recover(); r != nil {
				utils.Error("订阅任务执行发生 panic: %v, 任务ID: %s, 订阅名称: %s, URL: %s", r, task.ID, subName, url)
				reporter.ReportFail(fmt.Sprintf("任务异常崩溃: %v", r))
			}
		}()

		// 在调用前快速检查任务是否已被取消
		select {
		case <-ctx.Done():
			utils.Info("任务在执行前已被取消: %s", subName)
			return
		default:
		}
	}

	changedNodeIDs, usageInfo, err := loadClashConfigFromURLWithReporter(ctx, id, url, subName, downloadWithProxy, proxyLink, userAgent, requestHeaders, reporter, fetchUsageInfo, skipTLSVerify)
	if err != nil && ctx.Err() == nil {
		utils.Warn("订阅 [%s](ID=%d) 首次拉取失败，%v 后自动重试一次: %v", subName, id, pullRetryDelay, err)
		if pullRetryDelay > 0 {
			timer := time.NewTimer(pullRetryDelay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				utils.Info("订阅任务在重试等待阶段已取消: %s", subName)
				return
			}
		}
		if ctx.Err() != nil {
			utils.Info("订阅任务在重试前已取消: %s", subName)
			return
		}
		changedNodeIDs, usageInfo, err = loadClashConfigFromURLWithReporter(ctx, id, url, subName, downloadWithProxy, proxyLink, userAgent, requestHeaders, reporter, fetchUsageInfo, skipTLSVerify)
	}
	if err != nil {
		if ctx.Err() != nil {
			utils.Info("订阅任务在拉取阶段已取消，跳过熔断评估: %s", subName)
			return
		}
		// 上游订阅拉取重试后仍失败：先评估存量节点健康，避免面板瞬时故障误杀仍存活节点
		needVerify, circuitErr := models.RecordAirportPullErrorAndEvaluate(id, err.Error())
		if circuitErr != nil {
			utils.Warn("拉取失败记录并评估机场熔断状态失败 ID: %d: %v", id, circuitErr)
		} else if needVerify {
			verifyAirportConnectivityOnPullError(id, subName, airport, err.Error())
		}
		// 仅在失败时发送通知，成功通知由 node/sub.go 中的 scheduleClashToNodeLinks 发送
		// 这样可以避免重复通知，且成功通知包含更详细的节点统计信息
		if reporter != nil {
			reporter.ReportFail(err.Error())
		}
		notifications.Publish("subscription.sync_failed", notifications.Payload{
			Title:   "订阅更新失败",
			Message: fmt.Sprintf("订阅 [%s] 更新失败: %v", subName, err),
			Data: map[string]any{
				"id":     id,
				"name":   subName,
				"status": "error",
			},
		})
		return
	}

	// 更新用量信息（如果开启了获取用量信息且成功获取到）
	if fetchUsageInfo && usageInfo != nil && airport != nil {
		if updateErr := airport.UpdateUsageInfo(usageInfo.Upload, usageInfo.Download, usageInfo.Total, usageInfo.Expire); updateErr != nil {
			utils.Warn("更新机场用量信息失败 ID: %d: %v", id, updateErr)
		} else {
			utils.Info("成功更新机场 [%s] 用量信息", subName)
		}
	}

	// 预先判定是否紧随执行“更新后检测”，避免熔断恢复与后置检测产生竞态漏发未测死节点
	willRunPostDetect := false
	var postDetectNodeIDs []int
	var postDetectProfileID int
	var postDetectChangedOnly bool
	if airport != nil && airport.UpdateAfterDetect && airport.UpdateAfterDetectProfileID > 0 {
		postDetectProfileID = airport.UpdateAfterDetectProfileID
		postDetectChangedOnly = airport.UpdateAfterDetectChangedOnly
		nodeIDs, shouldRun, listErr := resolveUpdateAfterDetectNodeIDs(id, changedNodeIDs, postDetectChangedOnly)
		if listErr != nil {
			utils.Warn("获取机场节点失败，跳过更新后检测 - ID: %d, Error: %v", id, listErr)
		} else if shouldRun {
			willRunPostDetect = true
			postDetectNodeIDs = nodeIDs
		} else if postDetectChangedOnly {
			utils.Info("机场 [%s] 开启了仅检测变化/新增节点，但本次更新没有变化/新增节点，跳过更新后检测", subName)
		} else {
			utils.Warn("机场 [%s] 更新后检测已启用，但没有可检测节点", subName)
		}
	}

	// 拉取成功后记录成功状态并按节点健康评估熔断/自动恢复
	if circuitErr := models.RecordAirportPullSuccessAndEvaluate(id, willRunPostDetect); circuitErr != nil {
		utils.Warn("拉取成功后评估机场熔断状态失败 ID: %d: %v", id, circuitErr)
	}

	// 订阅更新成功后，应用自动标签规则
	go func() {
		updatedNodes, err := models.ListBySourceID(id)
		if err == nil && len(updatedNodes) > 0 {
			applyAutoTagRules(updatedNodes, "subscription_update")
		}
	}()

	// 订阅更新成功后，如机场开启“更新后检测”，则立即按指定策略补做一次机场内节点检测。
	if willRunPostDetect {
		go func(airportName string, nodeCheckProfileID int, nodeIDs []int, changedOnly bool) {
			if changedOnly {
				utils.Info("机场 [%s] 订阅更新完成，仅检测 %d 个变化/新增节点，策略 ID: %d", airportName, len(nodeIDs), nodeCheckProfileID)
			} else {
				utils.Info("机场 [%s] 订阅更新完成，立即执行节点检测策略 ID: %d", airportName, nodeCheckProfileID)
			}

			ExecuteNodeCheckWithProfile(nodeCheckProfileID, nodeIDs, models.TaskTriggerAirportUpdate)
		}(subName, postDetectProfileID, postDetectNodeIDs, postDetectChangedOnly)
	}
}

// resolveUpdateAfterDetectNodeIDs 解析更新后检测的目标节点；仅检测变化节点时，空变更代表跳过检测而不是回退到全机场。
func resolveUpdateAfterDetectNodeIDs(airportID int, changedNodeIDs []int, changedOnly bool) ([]int, bool, error) {
	if changedOnly {
		if len(changedNodeIDs) == 0 {
			return nil, false, nil
		}
		return changedNodeIDs, true, nil
	}

	updatedNodes, err := models.ListBySourceID(airportID)
	if err != nil {
		return nil, false, err
	}
	if len(updatedNodes) == 0 {
		return nil, false, nil
	}

	nodeIDs := make([]int, 0, len(updatedNodes))
	for _, n := range updatedNodes {
		nodeIDs = append(nodeIDs, n.ID)
	}
	return nodeIDs, true, nil
}

func defaultConnectivitySpeedTestConfig() *SpeedTestConfig {
	timeout := 5 * time.Second
	if timeoutStr, err := models.GetSetting("speed_test_timeout"); err == nil && strings.TrimSpace(timeoutStr) != "" {
		if sec, parseErr := strconv.Atoi(strings.TrimSpace(timeoutStr)); parseErr == nil && sec > 0 {
			timeout = time.Duration(sec) * time.Second
		}
	}
	testURL, _ := models.GetSetting("speed_test_url")
	latencyURL, _ := models.GetSetting("speed_test_latency_url")
	testURL = strings.TrimSpace(testURL)
	latencyURL = strings.TrimSpace(latencyURL)
	if latencyURL == "" {
		latencyURL = testURL
	}
	latencyConcurrency := 0
	if concStr, err := models.GetSetting("speed_test_latency_concurrency"); err == nil && strings.TrimSpace(concStr) != "" {
		if conc, parseErr := strconv.Atoi(strings.TrimSpace(concStr)); parseErr == nil && conc > 0 {
			latencyConcurrency = conc
		}
	}
	return &SpeedTestConfig{
		ExecutorType:       models.NodeCheckExecutorLocal,
		SpeedTestURL:       testURL,
		LatencyTestURL:     latencyURL,
		Timeout:            timeout,
		Mode:               "tcp",
		LatencyConcurrency: latencyConcurrency,
		IncludeHandshake:   true,
	}
}

func resolvePullErrorConnectivityCheckConfig(airport *models.Airport) *SpeedTestConfig {
	var cfg *SpeedTestConfig
	if airport != nil && airport.UpdateAfterDetectProfileID > 0 {
		if profile, err := models.GetNodeCheckProfileByID(airport.UpdateAfterDetectProfileID); err == nil && profile != nil {
			cfg = SpeedTestConfigFromProfile(profile)
		}
	}
	if cfg == nil {
		if profiles, err := models.ListEnabledNodeCheckProfiles(); err == nil && len(profiles) > 0 {
			selected := profiles[0]
			for _, p := range profiles[1:] {
				if p.ID < selected.ID {
					selected = p
				}
			}
			cfg = SpeedTestConfigFromProfile(&selected)
		}
	}
	if cfg == nil {
		cfg = defaultConnectivitySpeedTestConfig()
	}
	// 强制快速纯连通性模式：绝不消耗 IP 质量/解锁配额，也不覆盖历史测速结果
	cfg.Mode = "tcp"
	cfg.DetectQuality = false
	cfg.DetectUnlock = false
	cfg.DetectCountry = false
	cfg.SkipTestedQuality = false
	cfg.ForceQualityRecheck = false
	cfg.PreserveSpeedResult = true
	cfg.PersistHost = false
	return cfg
}

func verifyAirportConnectivityOnPullError(airportID int, subName string, airport *models.Airport, errMsg string) {
	nodes, listErr := models.ListBySourceID(airportID)
	if listErr != nil {
		utils.Warn("拉取失败后获取机场 [%s](ID=%d) 存量节点失败，走无探针兜底判定: %v", subName, airportID, listErr)
		if fbErr := models.FinalizeAirportPullErrorWithoutProbe(airportID, errMsg); fbErr != nil {
			utils.Warn("机场 [%s](ID=%d) 无探针兜底熔断判定失败: %v", subName, airportID, fbErr)
		}
		return
	}
	if len(nodes) == 0 {
		if fbErr := models.FinalizeAirportPullErrorWithoutProbe(airportID, errMsg); fbErr != nil {
			utils.Warn("机场 [%s](ID=%d) 空节点兜底熔断判定失败: %v", subName, airportID, fbErr)
		}
		return
	}

	cfg := resolvePullErrorConnectivityCheckConfig(airport)
	taskName := "拉取失败连通性复核"
	if strings.TrimSpace(subName) != "" {
		taskName = "拉取失败连通性复核 - " + strings.TrimSpace(subName)
	}
	utils.Info("机场 [%s](ID=%d) 上游订阅拉取失败，立即对 %d 个存量节点执行纯连通性复核", subName, airportID, len(nodes))
	outcome := runSpeedTestWithConfig(nodes, models.TaskTriggerAirportUpdate, taskName, cfg)

	needFallback := !outcome.executed || outcome.abortFailSafe || outcome.cancelled || !outcome.persisted || outcome.resultCount < len(nodes)
	if !needFallback {
		total, _, untested, healthErr := models.GetAirportNodesHealthCounts(airportID)
		if healthErr != nil || total == 0 || untested > 0 {
			needFallback = true
		}
	}
	if needFallback {
		if fbErr := models.FinalizeAirportPullErrorWithoutProbe(airportID, errMsg); fbErr != nil {
			utils.Warn("机场 [%s](ID=%d) 连通性复核未完成兜底熔断判定失败: %v", subName, airportID, fbErr)
		}
	}
}
