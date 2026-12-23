package scheduler

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sublink/constants"
	"sublink/models"
	"sublink/node/protocol"
	"sublink/services/geoip"
	"sublink/services/notifications"
	"sublink/services/probe"
	"sublink/utils"
	"sync"
	"time"
)

const (
	// defaultRemotePipelineWorkers 远端延迟/质量检测默认的并发批次数（3路流水线，自动并发封顶 36，每批 12）
	defaultRemotePipelineWorkers = 3
	// defaultRemoteMaxAutoConcurrency 非 mihomo 模式下未显式配置 LatencyConcurrency 时的默认总并发上限
	defaultRemoteMaxAutoConcurrency = 36
	// defaultRemoteFallbackConcurrency 探针未上报 MaxConcurrency 时的默认总并发数
	defaultRemoteFallbackConcurrency = 24
	// remoteRetryBatchSize 二次低并发复测默认单批最大节点数（<=36 节点 / mihomo 模式）
	remoteRetryBatchSize = 12
	// remoteRetryLargeBatchSize 大批量二次复测（>36 节点）单批最大节点数
	remoteRetryLargeBatchSize = 16
	// remoteRetrySmallThreshold 小批量串行复测上限（<=12 维持 1x4 极低并发）
	remoteRetrySmallThreshold = 12
	// remoteRetryMediumThreshold 中批量复测上限（13..36 使用 2x5）
	remoteRetryMediumThreshold = 36
	// remoteRetryConcurrency 小批量二次低并发复测并发度
	remoteRetryConcurrency = 4
)

// remoteRetryCooldown 远端探测二次低并发复测前的冷却等待时长（单测可覆写以加速执行）
var remoteRetryCooldown = 800 * time.Millisecond

// 远端探针冷启动健康检查参数（单测可覆写以加速执行）
var (
	remoteHealthTimeout     = 8 * time.Second
	remoteHealthMaxAttempts = 3
	remoteHealthRetryDelay  = 1500 * time.Millisecond
)

type remoteProbeLockEntry struct {
	sem  chan struct{}
	refs int
}

var (
	remoteProbeLocksMu sync.Mutex
	remoteProbeLocks   = make(map[string]*remoteProbeLockEntry)
)

type remoteBatchJob struct {
	chunk       []models.Node
	skipQuality bool
}

type remoteRetryCandidate struct {
	node        models.Node
	resultIdx   int
	skipQuality bool
}

type convertedRemoteProbeResult struct {
	result             models.SpeedTestResult
	isSuccess          bool
	countedQualitySkip bool
}

func normalizeRemoteProbeLockKey(rawURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return strings.ToLower(trimmed)
	}
	scheme := strings.ToLower(parsed.Scheme)
	host := strings.ToLower(parsed.Host)
	if (scheme == "http" && strings.HasSuffix(host, ":80")) || (scheme == "https" && strings.HasSuffix(host, ":443")) {
		if h, _, splitErr := net.SplitHostPort(host); splitErr == nil {
			host = h
			if strings.Contains(host, ":") {
				host = "[" + host + "]"
			}
		}
	}
	path := strings.TrimRight(parsed.EscapedPath(), "/")
	return scheme + "://" + host + path
}

// acquireRemoteProbeLock 按规范化主探针地址串行化远端探测阶段；不同探针地址互不阻塞。
func acquireRemoteProbeLock(ctx context.Context, probeKey string) (func(), bool) {
	if probeKey == "" {
		return func() {}, true
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, false
	}

	remoteProbeLocksMu.Lock()
	entry, ok := remoteProbeLocks[probeKey]
	if !ok {
		entry = &remoteProbeLockEntry{sem: make(chan struct{}, 1)}
		remoteProbeLocks[probeKey] = entry
	}
	entry.refs++
	remoteProbeLocksMu.Unlock()

	releaseRef := func() {
		remoteProbeLocksMu.Lock()
		entry.refs--
		if entry.refs == 0 && remoteProbeLocks[probeKey] == entry {
			delete(remoteProbeLocks, probeKey)
		}
		remoteProbeLocksMu.Unlock()
	}

	makeUnlock := func() func() {
		var once sync.Once
		return func() {
			once.Do(func() {
				<-entry.sem
				releaseRef()
			})
		}
	}

	select {
	case entry.sem <- struct{}{}:
		return makeUnlock(), true
	default:
		utils.Info("远端探针 %s 正忙，当前任务排队等待串行执行", probeKey)
	}

	var doneCh <-chan struct{}
	if ctx != nil {
		doneCh = ctx.Done()
	}
	select {
	case entry.sem <- struct{}{}:
		return makeUnlock(), true
	case <-doneCh:
		releaseRef()
		return nil, false
	}
}

func normalizeEntryHost(raw string) string {
	h := strings.TrimSpace(raw)
	if h == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
}

func resolveNodeEntryHost(n models.Node) string {
	if host := normalizeEntryHost(n.LinkHost); host != "" {
		return host
	}
	link := strings.TrimSpace(n.Link)
	if link == "" {
		return ""
	}
	// VMess 的 ExtractLinkIdentity 保留了历史 WS Host 语义，此处优先取实际连接的中转入口 Add
	if strings.HasPrefix(strings.ToLower(link), "vmess://") {
		if vm, err := protocol.DecodeVMESSURL(link); err == nil {
			if host := normalizeEntryHost(vm.Add); host != "" {
				return host
			}
		}
	}
	if identity, err := protocol.ExtractLinkIdentity(link); err == nil {
		if host := normalizeEntryHost(identity.Host); host != "" {
			return host
		}
		if host := normalizeEntryHost(identity.Address); host != "" {
			return host
		}
	}
	if parsed, err := url.Parse(link); err == nil {
		if host := normalizeEntryHost(parsed.Hostname()); host != "" {
			return host
		}
	}
	return ""
}

// interleaveNodesByEntryHost 按规范化入口 Host 进行 Round-Robin 条带交错（保留同 Host 桶内相对顺序），
// 避免共享同一中转入口的连续节点集中在同一批次突发握手触发限流。
func interleaveNodesByEntryHost(nodes []models.Node) []models.Node {
	if len(nodes) <= 1 {
		return append([]models.Node(nil), nodes...)
	}
	order := make([]string, 0, len(nodes))
	buckets := make(map[string][]models.Node, len(nodes))
	for _, n := range nodes {
		host := resolveNodeEntryHost(n)
		if _, exists := buckets[host]; !exists {
			order = append(order, host)
		}
		buckets[host] = append(buckets[host], n)
	}
	if len(order) <= 1 {
		return append([]models.Node(nil), nodes...)
	}

	result := make([]models.Node, 0, len(nodes))
	active := order
	for round := 0; len(active) > 0; round++ {
		nextActive := active[:0]
		for _, host := range active {
			bucket := buckets[host]
			result = append(result, bucket[round])
			if round+1 < len(bucket) {
				nextActive = append(nextActive, host)
			}
		}
		active = nextActive
	}
	return result
}

func appendRemoteBatchJobs(dst []remoteBatchJob, list []models.Node, skipQuality bool, batchSize int) []remoteBatchJob {
	if batchSize <= 0 {
		batchSize = probe.DefaultBatchSize
	}
	for startIdx := 0; startIdx < len(list); startIdx += batchSize {
		endIdx := startIdx + batchSize
		if endIdx > len(list) {
			endIdx = len(list)
		}
		dst = append(dst, remoteBatchJob{chunk: list[startIdx:endIdx], skipQuality: skipQuality})
	}
	return dst
}

// normalizeRemoteProbeLink 为仅携带 Shadowrocket peer= 参数而缺省 sni= 的 TLS 代理链接
// 无损补齐查询参数 sni=，使未升级的远端探针二进制也能正确携带 TLS SNI，且绝不改写原链的
// userinfo、password、host:port、其他查询参数或 #fragment。
func normalizeRemoteProbeLink(rawLink string) string {
	lower := strings.ToLower(rawLink)
	supported := false
	for _, prefix := range []string{
		"trojan://",
		"vless://",
		"hy2://",
		"hysteria2://",
		"tuic://",
		"anytls://",
		"https://",
	} {
		if strings.HasPrefix(lower, prefix) {
			supported = true
			break
		}
	}
	if !supported {
		return rawLink
	}

	head := rawLink
	fragment := ""
	if hashIdx := strings.IndexByte(rawLink, '#'); hashIdx >= 0 {
		head = rawLink[:hashIdx]
		fragment = rawLink[hashIdx:]
	}

	qIdx := strings.IndexByte(head, '?')
	if qIdx < 0 {
		return rawLink
	}
	rawQuery := head[qIdx+1:]
	if rawQuery == "" {
		return rawLink
	}

	q, _ := url.ParseQuery(rawQuery)
	if strings.TrimSpace(q.Get("sni")) != "" {
		return rawLink
	}
	peer := strings.TrimSpace(q.Get("peer"))
	if peer == "" {
		return rawLink
	}

	escapedSNI := url.QueryEscape(peer)
	if q.Has("sni") {
		parts := strings.Split(rawQuery, "&")
		replaced := false
		for i, part := range parts {
			rawKey, _, _ := strings.Cut(part, "=")
			if key, err := url.QueryUnescape(rawKey); err == nil && key == "sni" {
				parts[i] = "sni=" + escapedSNI
				replaced = true
				break
			}
		}
		if replaced {
			return head[:qIdx+1] + strings.Join(parts, "&") + fragment
		}
	}

	sep := "&"
	if strings.HasSuffix(rawQuery, "&") {
		sep = ""
	}
	return head[:qIdx+1] + rawQuery + sep + "sni=" + escapedSNI + fragment
}

func buildRemoteBatchRequest(
	chunk []models.Node,
	skipQuality bool,
	config *SpeedTestConfig,
	speedTestMode string,
	timeoutSec int,
	concurrency int,
	unlockProviders []string,
) (probe.BatchProbeRequest, map[int]models.Node) {
	inputs := make([]probe.ProbeNodeInput, 0, len(chunk))
	nodeByID := make(map[int]models.Node, len(chunk))
	for _, n := range chunk {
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
			Link:             normalizeRemoteProbeLink(n.Link),
			ClashExtra:       n.ClashExtra,
			DialerName:       dialerName,
			DialerLink:       normalizeRemoteProbeLink(dialerLink),
			DialerClashExtra: dialerExtra,
		})
		nodeByID[n.ID] = n
	}

	batchDetectCountry := config.DetectCountry
	batchDetectQuality := config.DetectQuality
	batchLandingIPURL := config.LandingIPURL
	if skipQuality {
		// 有效期内老节点：关闭远端 IPPure 质量请求，强制保留轻量落地 IP 核对以检测动态换 IP
		batchDetectQuality = false
		batchDetectCountry = true
		if strings.TrimSpace(batchLandingIPURL) == "" {
			batchLandingIPURL = "https://api.ipify.org"
		}
	}

	return probe.BatchProbeRequest{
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
		Concurrency:        concurrency,
		Nodes:              inputs,
	}, nodeByID
}

func convertRemoteProbeResult(
	n models.Node,
	itemRes probe.ProbeNodeResult,
	speedTestMode string,
	preserveSpeed bool,
	skipQuality bool,
	config *SpeedTestConfig,
	nowStr string,
	recordTraffic func(n models.Node, bytesDownloaded int64),
) convertedRemoteProbeResult {
	if itemRes.BytesDownloaded > 0 && recordTraffic != nil {
		recordTraffic(n, itemRes.BytesDownloaded)
	}

	prevLandingIP := strings.TrimSpace(n.LandingIP)
	isSuccess := false
	speedCheckAt := ""

	if speedTestMode == "tcp" {
		if itemRes.DelayStatus == constants.StatusSuccess && itemRes.DelayMs >= 0 {
			isSuccess = true
			n.DelayTime = itemRes.DelayMs
			n.DelayStatus = constants.StatusSuccess
			if !preserveSpeed {
				n.Speed = 0
				n.SpeedStatus = constants.StatusUntested
			}
		} else {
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
			n.DelayTime = itemRes.DelayMs
			n.DelayStatus = constants.StatusSuccess
			n.Speed = itemRes.SpeedMBps
			n.SpeedStatus = constants.StatusSuccess
		} else {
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
	countedQualitySkip := false
	if skipQuality {
		if !isSuccess {
			// 节点偶发超时/挂掉时保留原有已测质量与 QualityCheckAt，避免恢复后重复请求质量接口
			preserveOrResetQualityOnFailure(&n)
			qualitySkipped = true
		} else if isSameOrEmptyLandingIP(prevLandingIP, newLandingIP) {
			// 落地 IP 未变：100% 保留原有质量/纯净度/QualityCheckAt，跳过后续 L2 富化，全程 0 质量请求
			qualitySkipped = true
			countedQualitySkip = true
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

	return convertedRemoteProbeResult{
		result: models.SpeedTestResult{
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
		},
		isSuccess:          isSuccess,
		countedQualitySkip: countedQualitySkip,
	}
}

func isPermanentRemoteProbeParseError(errStr string) bool {
	msg := strings.ToLower(strings.TrimSpace(errStr))
	if msg == "" {
		return false
	}
	for _, marker := range []string{
		"不支持",
		"parse link error",
		"convert link to proxy error",
		"marshal proxy error",
		"unmarshal proxy map error",
		"parse dialer link error",
		"create mihomo adapter error",
		"create dialer adapter error",
		"create proxy adapter with dialer error",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

func shouldRetryRemoteProbeResult(converted convertedRemoteProbeResult, itemRes probe.ProbeNodeResult) bool {
	if converted.isSuccess || itemRes.DelayStatus == constants.StatusUntested {
		return false
	}
	if converted.result.DelayStatus != constants.StatusTimeout && converted.result.DelayStatus != constants.StatusError {
		return false
	}
	if itemRes.DelayStatus == constants.StatusError && isPermanentRemoteProbeParseError(itemRes.Error) {
		return false
	}
	return true
}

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
	probeURLs := models.ParseProbeURLList(config.ProbeURL)
	probeClient, err := probe.NewClient(probe.ClientConfig{
		ProbeURLs:         probeURLs,
		Token:             config.ProbeToken,
		ProxyURL:          config.ProbeProxyURL,
		HealthTimeout:     remoteHealthTimeout,
		HealthMaxAttempts: remoteHealthMaxAttempts,
		HealthRetryDelay:  remoteHealthRetryDelay,
	})
	if err != nil {
		triggerProbeFailSafe(taskID, tm, err)
		return true
	}
	defer probeClient.CloseIdleConnections()

	if len(probeURLs) > 0 {
		primaryProbeKey := normalizeRemoteProbeLockKey(probeURLs[0])
		releaseProbeLock, acquired := acquireRemoteProbeLock(ctx, primaryProbeKey)
		if !acquired {
			*cancelled = true
			utils.Info("远端探测任务在等待探针锁 %s 时已取消", primaryProbeKey)
			return false
		}
		defer releaseProbeLock()
	}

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
			if speedTestMode != "mihomo" && reqConc > defaultRemoteMaxAutoConcurrency {
				reqConc = defaultRemoteMaxAutoConcurrency
			}
		} else {
			reqConc = defaultRemoteFallbackConcurrency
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

	skipQualityNodes = interleaveNodesByEntryHost(skipQualityNodes)
	needQualityNodes = interleaveNodesByEntryHost(needQualityNodes)

	chunks := make([]remoteBatchJob, 0, (len(skipQualityNodes)+batchSize-1)/batchSize+(len(needQualityNodes)+batchSize-1)/batchSize)
	chunks = appendRemoteBatchJobs(chunks, skipQualityNodes, true, batchSize)
	chunks = appendRemoteBatchJobs(chunks, needQualityNodes, false, batchSize)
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

	jobsCh := make(chan remoteBatchJob, len(chunks))
	for _, job := range chunks {
		jobsCh <- job
	}
	close(jobsCh)

	preserveSpeed := speedTestMode == "tcp" && config.PreserveSpeedResult

	var (
		stateMu         sync.Mutex
		failSafeCause   error
		abortedPartial  bool
		retryCandidates []remoteRetryCandidate
		wg              sync.WaitGroup
	)

	workerFn := func() {
		defer wg.Done()
		for job := range jobsCh {
			if batchCtx.Err() != nil {
				return
			}

			batchReq, nodeByID := buildRemoteBatchRequest(
				job.chunk,
				job.skipQuality,
				config,
				speedTestMode,
				timeoutSec,
				perWorkerConc,
				unlockProviders,
			)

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

				converted := convertRemoteProbeResult(n, itemRes, speedTestMode, preserveSpeed, job.skipQuality, config, nowStr, recordTraffic)
				if converted.isSuccess {
					*successCount++
				} else {
					*failCount++
				}
				if converted.countedQualitySkip && qualitySkippedCount != nil {
					*qualitySkippedCount++
				}

				resultIdx := len(*speedTestResults)
				*speedTestResults = append(*speedTestResults, converted.result)
				if shouldRetryRemoteProbeResult(converted, itemRes) {
					retryCandidates = append(retryCandidates, remoteRetryCandidate{
						node:        n,
						resultIdx:   resultIdx,
						skipQuality: job.skipQuality,
					})
				}

				if tm != nil {
					statusStr := "failed"
					if converted.isSuccess {
						statusStr = "success"
					}
					displayItem := formatNodeDisplayItem(n.Name, n.Group, n.Source)
					_ = tm.UpdateProgress(taskID, currentCompleted, displayItem, map[string]any{
						"status":  statusStr,
						"phase":   "remote_probe",
						"mode":    speedTestMode,
						"latency": converted.result.DelayTime,
						"speed":   converted.result.Speed,
					})
				}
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

	if !abortedPartial && failSafeCause == nil && len(retryCandidates) > 0 {
		runRemoteRetryStage(
			ctx,
			taskID,
			tm,
			probeClient,
			activeProbeURL,
			retryCandidates,
			config,
			speedTestMode,
			preserveSpeed,
			timeoutSec,
			reqConc,
			unlockProviders,
			totalNodes,
			speedTestResults,
			successCount,
			failCount,
			qualitySkippedCount,
			completedCount,
			cancelled,
			recordTraffic,
		)
	}

	return false
}

// resolveRemoteRetrySchedule 根据待复核异常节点规模、测速模式与首轮并发度计算温和的自适应复测并发计划。
// 遵循不越界原则：100% 异常节点均会执行真实二次探测，同时控制总并发显著低于首轮并发以避免触发共享入口限流。
func resolveRemoteRetrySchedule(totalCandidates int, speedTestMode string, primaryReqConc int) (pipelineWorkers, batchSize, perBatchConc int) {
	if speedTestMode == "mihomo" {
		return 1, remoteRetryBatchSize, 1
	}

	switch {
	case totalCandidates <= remoteRetrySmallThreshold:
		pipelineWorkers = 1
		batchSize = remoteRetryBatchSize
		perBatchConc = remoteRetryConcurrency
	case totalCandidates <= remoteRetryMediumThreshold:
		pipelineWorkers = 2
		batchSize = remoteRetryBatchSize
		perBatchConc = 5
	default:
		pipelineWorkers = 2
		batchSize = remoteRetryLargeBatchSize
		perBatchConc = 8
	}

	if primaryReqConc > 0 && primaryReqConc < pipelineWorkers*perBatchConc {
		cappedTotal := max(primaryReqConc, remoteRetryConcurrency)
		perBatchConc = max((cappedTotal+pipelineWorkers-1)/pipelineWorkers, 1)
	}
	return pipelineWorkers, batchSize, perBatchConc
}

func runRemoteRetryStage(
	ctx context.Context,
	taskID string,
	tm TaskManagerInterface,
	probeClient *probe.Client,
	activeProbeURL string,
	retryCandidates []remoteRetryCandidate,
	config *SpeedTestConfig,
	speedTestMode string,
	preserveSpeed bool,
	timeoutSec int,
	primaryReqConc int,
	unlockProviders []string,
	totalNodes int,
	speedTestResults *[]models.SpeedTestResult,
	successCount *int32,
	failCount *int32,
	qualitySkippedCount *int32,
	completedCount *int32,
	cancelled *bool,
	recordTraffic func(n models.Node, bytesDownloaded int64),
) {
	candidateByNodeID := make(map[int]remoteRetryCandidate, len(retryCandidates))
	var retrySkipNodes, retryNeedNodes []models.Node
	for _, cand := range retryCandidates {
		if _, exists := candidateByNodeID[cand.node.ID]; exists {
			continue
		}
		candidateByNodeID[cand.node.ID] = cand
		if cand.skipQuality {
			retrySkipNodes = append(retrySkipNodes, cand.node)
		} else {
			retryNeedNodes = append(retryNeedNodes, cand.node)
		}
	}

	totalCandidates := len(candidateByNodeID)
	if totalCandidates == 0 {
		return
	}
	if ctx.Err() != nil {
		*cancelled = true
		utils.Info("远端探测任务在二次复测前已取消 (已完成: %d/%d)", *completedCount, totalNodes)
		return
	}

	var (
		retryMu      sync.Mutex
		retryAborted bool
		rescuedCount int
		retriedDone  int
	)

	if tm != nil && taskID != "" {
		_ = tm.UpdateTotal(taskID, totalNodes+totalCandidates)
		defer func() {
			if !*cancelled && ctx.Err() == nil {
				retryMu.Lock()
				done := retriedDone
				retryMu.Unlock()
				restoredProgress := min(int(*completedCount), totalNodes)
				_ = tm.UpdateProgress(taskID, restoredProgress, fmt.Sprintf("二次复核完成 (%d/%d)", done, totalCandidates), map[string]any{
					"status":       "progress",
					"phase":        "remote_probe_retry",
					"mode":         speedTestMode,
					"retryCurrent": done,
					"retryTotal":   totalCandidates,
				})
				_ = tm.UpdateTotal(taskID, totalNodes)
			}
		}()
	}

	cooldown := remoteRetryCooldown
	if cooldown > 0 {
		timer := time.NewTimer(cooldown)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			*cancelled = true
			utils.Info("远端探测任务在二次复测冷却阶段已取消 (已完成: %d/%d)", *completedCount, totalNodes)
			return
		}
	} else if ctx.Err() != nil {
		*cancelled = true
		utils.Info("远端探测任务在二次复测前已取消 (已完成: %d/%d)", *completedCount, totalNodes)
		return
	}

	retrySkipNodes = interleaveNodesByEntryHost(retrySkipNodes)
	retryNeedNodes = interleaveNodesByEntryHost(retryNeedNodes)

	pipelineWorkers, retryBatchSize, retryPerBatchConc := resolveRemoteRetrySchedule(totalCandidates, speedTestMode, primaryReqConc)
	retryChunks := make([]remoteBatchJob, 0, (len(retrySkipNodes)+retryBatchSize-1)/retryBatchSize+(len(retryNeedNodes)+retryBatchSize-1)/retryBatchSize)
	retryChunks = appendRemoteBatchJobs(retryChunks, retrySkipNodes, true, retryBatchSize)
	retryChunks = appendRemoteBatchJobs(retryChunks, retryNeedNodes, false, retryBatchSize)
	if len(retryChunks) == 0 {
		return
	}
	if pipelineWorkers > len(retryChunks) {
		pipelineWorkers = len(retryChunks)
	}
	if pipelineWorkers < 1 {
		pipelineWorkers = 1
	}

	if tm != nil && ctx.Err() == nil {
		firstCandidate := retryChunks[0].chunk[0]
		firstCandidateDisplay := formatNodeDisplayItem(firstCandidate.Name, firstCandidate.Group, firstCandidate.Source)
		_ = tm.UpdateProgress(taskID, int(*completedCount), fmt.Sprintf("二次复核 (0/%d) · %s", totalCandidates, firstCandidateDisplay), map[string]any{
			"status":       "progress",
			"phase":        "remote_probe_retry",
			"mode":         speedTestMode,
			"retryCurrent": 0,
			"retryTotal":   totalCandidates,
		})
	}

	retryTimeoutSec := min(max(timeoutSec, 4), 15)

	retryCtx, retryCancel := context.WithCancel(ctx)
	defer retryCancel()

	retryJobsCh := make(chan remoteBatchJob, len(retryChunks))
	for _, job := range retryChunks {
		retryJobsCh <- job
	}
	close(retryJobsCh)

	var (
		processedIDs = make(map[int]bool, totalCandidates)
		wg           sync.WaitGroup
	)

	workerFn := func() {
		defer wg.Done()
		for job := range retryJobsCh {
			if retryCtx.Err() != nil {
				return
			}

			retryReq, _ := buildRemoteBatchRequest(
				job.chunk,
				job.skipQuality,
				config,
				speedTestMode,
				retryTimeoutSec,
				retryPerBatchConc,
				unlockProviders,
			)
			retryResp, retryErr := probeClient.ProbeBatch(retryCtx, activeProbeURL, retryReq)
			if retryErr != nil {
				if ctx.Err() != nil {
					retryMu.Lock()
					*cancelled = true
					retryMu.Unlock()
					retryCancel()
					return
				}
				if retryCtx.Err() != nil {
					return
				}
				retryMu.Lock()
				if !retryAborted {
					retryAborted = true
					utils.Warn("远端探针二次复测批次请求失败，保留首轮探测结果: %v", retryErr)
					retryCancel()
				}
				retryMu.Unlock()
				return
			}
			if retryResp == nil {
				continue
			}

			nowStr := time.Now().Format("2006-01-02 15:04:05")
			retryMu.Lock()
			for _, itemRes := range retryResp.Results {
				cand, ok := candidateByNodeID[itemRes.NodeID]
				if !ok || processedIDs[itemRes.NodeID] {
					continue
				}
				processedIDs[itemRes.NodeID] = true
				retriedDone++

				converted := convertRemoteProbeResult(cand.node, itemRes, speedTestMode, preserveSpeed, cand.skipQuality, config, nowStr, recordTraffic)
				itemStatus := "failed"
				progressMeta := map[string]any{
					"status":       itemStatus,
					"phase":        "remote_probe_retry",
					"mode":         speedTestMode,
					"retryCurrent": retriedDone,
					"retryTotal":   totalCandidates,
				}
				if converted.isSuccess {
					(*speedTestResults)[cand.resultIdx] = converted.result
					*successCount++
					*failCount--
					if converted.countedQualitySkip && qualitySkippedCount != nil {
						*qualitySkippedCount++
					}
					rescuedCount++
					progressMeta["status"] = "success"
					progressMeta["latency"] = converted.result.DelayTime
					progressMeta["speed"] = converted.result.Speed
				}

				if tm != nil {
					displayItem := formatNodeDisplayItem(cand.node.Name, cand.node.Group, cand.node.Source)
					_ = tm.UpdateProgress(taskID, totalNodes+retriedDone, fmt.Sprintf("二次复核 (%d/%d) · %s", retriedDone, totalCandidates, displayItem), progressMeta)
				}
			}
			retryMu.Unlock()
		}
	}

	wg.Add(pipelineWorkers)
	for i := 0; i < pipelineWorkers; i++ {
		go workerFn()
	}
	wg.Wait()

	if ctx.Err() != nil {
		*cancelled = true
		utils.Info("远端探测任务在二次复测阶段已取消 (已完成: %d/%d)", *completedCount, totalNodes)
		return
	}

	utils.Info("[二次复测] 远端探针自适应复核 %d 个异常节点完成 (流水线=%d, 批大小=%d, 每批并发=%d, 超时=%ds)：成功捞回 %d 个，确认不可用 %d 个",
		totalCandidates, pipelineWorkers, retryBatchSize, retryPerBatchConc, retryTimeoutSec, rescuedCount, totalCandidates-rescuedCount)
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
