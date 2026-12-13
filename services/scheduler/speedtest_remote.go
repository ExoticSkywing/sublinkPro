package scheduler

import (
	"context"
	"fmt"
	"strings"
	"sublink/constants"
	"sublink/models"
	"sublink/services/geoip"
	"sublink/services/notifications"
	"sublink/services/probe"
	"sublink/utils"
	"sync"
	"time"
)

// defaultRemotePipelineWorkers 远端延迟/质量检测默认的并发批次数（3路 × 20节点 = 60节点同时在飞）
const defaultRemotePipelineWorkers = 3

// executeRemoteSpeedTestStage 通过远端探针多路流水线分批执行节点检测；
// 当返回 abortFailSafe=true 时，表示所有探针离线或认证失败已触发 Fail-Safe 熔断，调用方必须直接退出且不改库不触发标签。
func executeRemoteSpeedTestStage(
	ctx context.Context,
	taskID string,
	tm TaskManagerInterface,
	nodes []models.Node,
	config *SpeedTestConfig,
	speedTestResults *[]models.SpeedTestResult,
	successCount *int32,
	failCount *int32,
	qualitySkippedCount *int32,
	completedCount *int32,
	cancelled *bool,
	recordTraffic func(n models.Node, bytesDownloaded int64),
) (abortFailSafe bool) {
	probeClient, err := probe.NewClient(probe.ClientConfig{
		ProbeURLs:     models.ParseProbeURLList(config.ProbeURL),
		Token:         config.ProbeToken,
		ProxyURL:      config.ProbeProxyURL,
		HealthTimeout: 5 * time.Second,
	})
	if err != nil {
		triggerProbeFailSafe(taskID, tm, err)
		return true
	}
	defer probeClient.CloseIdleConnections()

	healthRes, err := probeClient.SelectHealthyProbe(ctx)
	if err != nil {
		if ctx.Err() != nil {
			*cancelled = true
			return false
		}
		triggerProbeFailSafe(taskID, tm, err)
		return true
	}

	speedTestMode := config.Mode
	if speedTestMode == "" {
		speedTestMode = "tcp"
	}
	timeoutSec := int(config.Timeout.Seconds())
	if timeoutSec <= 0 {
		timeoutSec = 8
	}

	reqConc := config.LatencyConcurrency
	if speedTestMode == "mihomo" && config.SpeedConcurrency > 0 {
		reqConc = config.SpeedConcurrency
	}
	if reqConc <= 0 {
		if healthRes.Health.MaxConcurrency > 0 {
			reqConc = healthRes.Health.MaxConcurrency
		} else {
			reqConc = 24
		}
	}

	unlockProviders := models.NormalizeUnlockProviders(config.UnlockProviders)
	batchSize := probe.DefaultBatchSize
	totalNodes := len(nodes)
	if totalNodes == 0 {
		return false
	}

	// 按小批次切分任务列表，兼顾实时进度刷新与消除单批木桶等待；
	// 开启增量质量免测且未强制重测时，按有效期内已测老节点 vs 待测节点拆分批次，免测批次下发 DetectQuality=false 且 DetectCountry=true
	type batchJob struct {
		chunk       []models.Node
		skipQuality bool
	}

	appendChunks := func(dst []batchJob, list []models.Node, skipQuality bool) []batchJob {
		for startIdx := 0; startIdx < len(list); startIdx += batchSize {
			endIdx := startIdx + batchSize
			if endIdx > len(list) {
				endIdx = len(list)
			}
			dst = append(dst, batchJob{chunk: list[startIdx:endIdx], skipQuality: skipQuality})
		}
		return dst
	}

	var skipQualityNodes, needQualityNodes []models.Node
	if config.DetectQuality && config.SkipTestedQuality && !config.ForceQualityRecheck {
		now := time.Now()
		ttl := resolveQualityCacheTTL(config)
		for _, n := range nodes {
			if models.ShouldSkipNodeQualityCheck(n, ttl, now) {
				skipQualityNodes = append(skipQualityNodes, n)
			} else {
				needQualityNodes = append(needQualityNodes, n)
			}
		}
	} else {
		needQualityNodes = nodes
	}

	chunks := make([]batchJob, 0, (len(skipQualityNodes)+batchSize-1)/batchSize+(len(needQualityNodes)+batchSize-1)/batchSize)
	chunks = appendChunks(chunks, skipQualityNodes, true)
	chunks = appendChunks(chunks, needQualityNodes, false)
	if len(skipQualityNodes) > 0 {
		utils.Info("远端探测启用质量增量免测：免测老节点 %d 个（仅测延迟+核对落地IP），需测质量节点 %d 个", len(skipQualityNodes), len(needQualityNodes))
	}

	// 仅在 tcp（延迟/落地/质量）模式开启 3 路流水线并发；mihomo 带宽测速保持单路避免互相抢占带宽
	pipelineWorkers := 1
	if speedTestMode != "mihomo" && len(chunks) > 1 {
		pipelineWorkers = defaultRemotePipelineWorkers
		if len(chunks) < pipelineWorkers {
			pipelineWorkers = len(chunks)
		}
		if reqConc < pipelineWorkers {
			pipelineWorkers = reqConc
		}
		if pipelineWorkers < 1 {
			pipelineWorkers = 1
		}
	}

	perWorkerConc := (reqConc + pipelineWorkers - 1) / pipelineWorkers
	if perWorkerConc < 1 {
		perWorkerConc = 1
	}

	activeProbeURL := healthRes.TargetURL
	utils.Info("远端探针就绪: %s (region=%s, rtt=%dms, mihomo=%s, maxConc=%d)，开始下发共 %d 个节点 (批次=%d, 流水线=%d, 每批并发=%d)",
		activeProbeURL, healthRes.Health.Region, healthRes.RTTMs, healthRes.Health.MihomoVersion,
		healthRes.Health.MaxConcurrency, totalNodes, len(chunks), pipelineWorkers, perWorkerConc)

	batchCtx, batchCancel := context.WithCancel(ctx)
	defer batchCancel()

	jobsCh := make(chan batchJob, len(chunks))
	for _, job := range chunks {
		jobsCh <- job
	}
	close(jobsCh)

	preserveSpeed := speedTestMode == "tcp" && config.PreserveSpeedResult

	var (
		stateMu        sync.Mutex
		failSafeCause  error
		abortedPartial bool
		wg             sync.WaitGroup
	)

	workerFn := func() {
		defer wg.Done()
		for job := range jobsCh {
			if batchCtx.Err() != nil {
				return
			}

			inputs := make([]probe.ProbeNodeInput, 0, len(job.chunk))
			nodeByID := make(map[int]models.Node, len(job.chunk))
			for _, n := range job.chunk {
				dialerName := ""
				dialerLink := ""
				dialerExtra := ""
				if n.DialerProxyName != "" {
					if dialerNode, found := models.GetNodeByName(n.DialerProxyName); found && dialerNode != nil {
						dialerName = dialerNode.EffectiveName()
						dialerLink = dialerNode.Link
						dialerExtra = dialerNode.ClashExtra
					}
				}
				inputs = append(inputs, probe.ProbeNodeInput{
					NodeID:           n.ID,
					Name:             n.Name,
					Link:             n.Link,
					ClashExtra:       n.ClashExtra,
					DialerName:       dialerName,
					DialerLink:       dialerLink,
					DialerClashExtra: dialerExtra,
				})
				nodeByID[n.ID] = n
			}

			batchDetectCountry := config.DetectCountry
			batchDetectQuality := config.DetectQuality
			batchLandingIPURL := config.LandingIPURL
			if job.skipQuality {
				// 有效期内老节点：关闭远端 IPPure 质量请求，强制保留轻量落地 IP 核对以检测动态换 IP
				batchDetectQuality = false
				batchDetectCountry = true
				if strings.TrimSpace(batchLandingIPURL) == "" {
					batchLandingIPURL = "https://api.ipify.org"
				}
			}

			batchReq := probe.BatchProbeRequest{
				Mode:               speedTestMode,
				TestURL:            config.SpeedTestURL,
				LatencyURL:         config.LatencyTestURL,
				TimeoutSeconds:     timeoutSec,
				IncludeHandshake:   config.IncludeHandshake,
				DetectCountry:      batchDetectCountry,
				LandingIPURL:       batchLandingIPURL,
				DetectQuality:      batchDetectQuality,
				QualityCheckURL:    resolveEffectiveQualityCheckURL(config.QualityCheckURL),
				DetectUnlock:       config.DetectUnlock,
				UnlockProviders:    unlockProviders,
				SpeedRecordMode:    config.SpeedRecordMode,
				PeakSampleInterval: config.PeakSampleInterval,
				Concurrency:        perWorkerConc,
				Nodes:              inputs,
			}

			stateMu.Lock()
			targetURL := activeProbeURL
			stateMu.Unlock()

			batchResp, batchErr := probeClient.ProbeBatch(batchCtx, targetURL, batchReq)
			if batchErr != nil {
				if ctx.Err() != nil || batchCtx.Err() != nil {
					return
				}
				// 探针中途闪断时尝试重新选择健康主备探针重试当前批次一次
				if fallbackHealth, reselectErr := probeClient.SelectHealthyProbe(batchCtx); reselectErr == nil {
					stateMu.Lock()
					activeProbeURL = fallbackHealth.TargetURL
					targetURL = activeProbeURL
					stateMu.Unlock()
					batchResp, batchErr = probeClient.ProbeBatch(batchCtx, targetURL, batchReq)
				}
			}

			if batchErr != nil {
				if ctx.Err() != nil {
					return
				}
				stateMu.Lock()
				if failSafeCause == nil && !abortedPartial {
					if len(*speedTestResults) == 0 {
						failSafeCause = batchErr
					} else {
						abortedPartial = true
						utils.Warn("远端探针中途断联，保留已完成 %d 个节点结果并中止剩余未测批次: %v", len(*speedTestResults), batchErr)
					}
					batchCancel()
				}
				stateMu.Unlock()
				return
			}

			nowStr := time.Now().Format("2006-01-02 15:04:05")

			stateMu.Lock()
			for _, itemRes := range batchResp.Results {
				n, ok := nodeByID[itemRes.NodeID]
				if !ok {
					continue
				}

				*completedCount++
				currentCompleted := int(*completedCount)

				if itemRes.BytesDownloaded > 0 && recordTraffic != nil {
					recordTraffic(n, itemRes.BytesDownloaded)
				}

				prevLandingIP := strings.TrimSpace(n.LandingIP)

				isSuccess := false
				speedCheckAt := ""

				if speedTestMode == "tcp" {
					if itemRes.DelayStatus == constants.StatusSuccess && itemRes.DelayMs >= 0 {
						isSuccess = true
						*successCount++
						n.DelayTime = itemRes.DelayMs
						n.DelayStatus = constants.StatusSuccess
						if !preserveSpeed {
							n.Speed = 0
							n.SpeedStatus = constants.StatusUntested
						}
					} else {
						*failCount++
						n.DelayTime = -1
						if itemRes.DelayStatus == constants.StatusError {
							n.DelayStatus = constants.StatusError
						} else {
							n.DelayStatus = constants.StatusTimeout
						}
						if !preserveSpeed {
							n.Speed = -1
							n.SpeedStatus = constants.StatusUntested
						}
					}
				} else {
					speedCheckAt = nowStr
					if itemRes.DelayStatus == constants.StatusSuccess && itemRes.SpeedStatus == constants.StatusSuccess {
						isSuccess = true
						*successCount++
						n.DelayTime = itemRes.DelayMs
						n.DelayStatus = constants.StatusSuccess
						n.Speed = itemRes.SpeedMBps
						n.SpeedStatus = constants.StatusSuccess
					} else {
						*failCount++
						if itemRes.DelayStatus == constants.StatusSuccess {
							n.DelayTime = itemRes.DelayMs
							n.DelayStatus = constants.StatusSuccess
						} else {
							n.DelayTime = -1
							n.DelayStatus = constants.StatusTimeout
						}
						n.Speed = -1
						n.SpeedStatus = constants.StatusError
					}
				}

				newLandingIP := strings.TrimSpace(itemRes.LandingIP)
				if isSuccess && newLandingIP != "" {
					n.LandingIP = newLandingIP
					if countryCode, geoErr := geoip.GetCountryISOCode(newLandingIP); geoErr == nil && countryCode != "" {
						n.LinkCountry = countryCode
					}
				}

				qualitySkipped := false
				if job.skipQuality {
					if !isSuccess {
						// 节点偶发超时/挂掉时保留原有已测质量与 QualityCheckAt，避免恢复后重复请求质量接口
						preserveOrResetQualityOnFailure(&n)
						qualitySkipped = true
					} else if isSameOrEmptyLandingIP(prevLandingIP, newLandingIP) {
						// 落地 IP 未变：100% 保留原有质量/纯净度/QualityCheckAt，跳过后续 L2 富化，全程 0 质量请求
						qualitySkipped = true
						if qualitySkippedCount != nil {
							*qualitySkippedCount++
						}
					} else {
						// 落地 IP 变更（动态家宽重拨或机场切换落地机）：清空旧 IP 质量，交由后续批量富化对新 LandingIP 自动补测
						resetNodeQualityInfo(&n)
					}
				} else if config.DetectQuality {
					applyNodeQualityResult(&n, itemRes.Quality, isSuccess, prevLandingIP, newLandingIP)
					if !isSuccess && hasValidHistoricalQuality(&n) {
						qualitySkipped = true
					}
					if isSuccess && newLandingIP == "" && n.LandingIP != "" && n.LandingIP != prevLandingIP {
						if countryCode, geoErr := geoip.GetCountryISOCode(n.LandingIP); geoErr == nil && countryCode != "" {
							n.LinkCountry = countryCode
						}
					}
				}

				if config.DetectUnlock && itemRes.UnlockSummary != nil {
					n.UnlockSummary = models.BuildUnlockSummaryJSON(*itemRes.UnlockSummary)
					n.UnlockCheckAt = itemRes.UnlockSummary.UpdatedAt
				}

				n.LatencyCheckAt = nowStr
				n.SpeedCheckAt = speedCheckAt

				*speedTestResults = append(*speedTestResults, models.SpeedTestResult{
					NodeID:          n.ID,
					Speed:           n.Speed,
					SpeedStatus:     n.SpeedStatus,
					DelayTime:       n.DelayTime,
					DelayStatus:     n.DelayStatus,
					LatencyCheckAt:  n.LatencyCheckAt,
					SpeedCheckAt:    n.SpeedCheckAt,
					LinkCountry:     n.LinkCountry,
					LandingIP:       n.LandingIP,
					SkipSpeedFields: preserveSpeed,
					IsBroadcast:     n.IsBroadcast,
					IsResidential:   n.IsResidential,
					FraudScore:      n.FraudScore,
					PurityScore:     n.PurityScore,
					PurityTier:      n.PurityTier,
					PurityDetail:    n.PurityDetail,
					QualityStatus:   n.QualityStatus,
					QualityFamily:   n.QualityFamily,
					QualityCheckAt:  n.QualityCheckAt,
					QualitySkipped:  qualitySkipped,
					UnlockSummary:   n.UnlockSummary,
					UnlockCheckAt:   n.UnlockCheckAt,
				})

				statusStr := "failed"
				if isSuccess {
					statusStr = "success"
				}
				displayItem := formatNodeDisplayItem(n.Name, n.Group, n.Source)
				_ = tm.UpdateProgress(taskID, currentCompleted, displayItem, map[string]any{
					"status":  statusStr,
					"phase":   "remote_probe",
					"latency": n.DelayTime,
					"speed":   n.Speed,
				})
			}
			stateMu.Unlock()
		}
	}

	wg.Add(pipelineWorkers)
	for i := 0; i < pipelineWorkers; i++ {
		go workerFn()
	}
	wg.Wait()

	if ctx.Err() != nil {
		*cancelled = true
		utils.Info("远端探测任务已取消 (已完成: %d/%d)", *completedCount, totalNodes)
		return false
	}
	if failSafeCause != nil && len(*speedTestResults) == 0 {
		triggerProbeFailSafe(taskID, tm, failSafeCause)
		return true
	}

	return false
}

func triggerProbeFailSafe(taskID string, tm TaskManagerInterface, cause error) {
	msg := fmt.Sprintf("远端探针离线或认证失败，已触发 Fail-Safe 保护中止任务（未修改任何节点状态或标签）: %v", cause)
	utils.Error("%s", msg)
	if tm != nil && taskID != "" {
		_ = tm.FailTask(taskID, msg)
	}
	notifications.Publish("task.speed_test_failed", notifications.Payload{
		Title:   "远端节点探针不可用 (Fail-Safe)",
		Message: msg,
		Data: map[string]any{
			"status": "failed",
			"reason": "remote_probe_unavailable",
		},
	})
}
