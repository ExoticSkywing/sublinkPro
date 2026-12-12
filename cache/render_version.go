package cache

import "sync/atomic"

var subscriptionRenderVersion atomic.Uint64

// GetSubscriptionRenderVersion 返回当前全局订阅渲染版本号（零锁原子读取）。
func GetSubscriptionRenderVersion() uint64 {
	return subscriptionRenderVersion.Load()
}

// BumpSubscriptionRenderVersion 递增并返回最新全局订阅渲染版本号，用于立即失效订阅渲染缓存。
func BumpSubscriptionRenderVersion() uint64 {
	return subscriptionRenderVersion.Add(1)
}
