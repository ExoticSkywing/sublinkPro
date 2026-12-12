package subcache

import (
	"bytes"
	"compress/gzip"
	"container/list"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sublink/cache"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	// DefaultMaxEntries 默认最大渲染缓存条目数（LRU 有界淘汰）。
	DefaultMaxEntries = 128
	// DefaultTTL 默认安全兜底过期时间，防止未覆盖路径导致长期陈旧缓存。
	DefaultTTL = 30 * time.Second
)

// Key 唯一标识一条订阅渲染缓存项。
// 内部自动拼接全局 cache.GetSubscriptionRenderVersion()，任意模型变更即刻自然失效。
type Key struct {
	Namespace   string // 业务命名空间，如 "normal"、"decoy:1"、"dist:active"
	SubID       int    // 订阅 ID
	ClientType  string // 客户端格式，如 "clash"、"v2ray"、"surge"、"singbox"
	TemplateSig string // 模板文件指纹（如 "<path>:<mtime>:<size>"），可使用 TemplateFileSig 生成
	Extra       string // 扩展维度，如 Host/Scheme、参数或可读 YAML 标记
}

// RenderResult 表示一次订阅渲染产出的内容与 MIME 类型。
type RenderResult struct {
	ContentType string
	Body        []byte
}

// RenderFunc 在缓存未命中时执行真正的订阅渲染逻辑。
type RenderFunc func(ctx context.Context) (RenderResult, error)

// Entry 表示单条已缓存的渲染产物，同时保留原始体与预压缩 Gzip 体。
// 调用方请将 RawBody 与 GzipBody 视为只读切片，不要原地修改。
type Entry struct {
	ContentType string
	RawBody     []byte
	GzipBody    []byte
	CreatedAt   time.Time
	Version     uint64
}

// CacheStats 表示缓存当前运行指标。
type CacheStats struct {
	Entries       int
	RenderVersion uint64
}

type lruItem struct {
	key   string
	entry *Entry
}

// Cache 是并发安全、基于 LRU + TTL + Singleflight + 预压缩 Gzip 的订阅渲染缓存。
type Cache struct {
	maxEntries int
	ttl        time.Duration
	now        func() time.Time

	mu              sync.Mutex
	items           map[string]*list.Element
	lru             *list.List
	lastSeenVersion uint64

	group singleflight.Group
}

var (
	defaultCache   = New(DefaultMaxEntries, DefaultTTL)
	gzipWriterPool = sync.Pool{
		New: func() any {
			w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
			return w
		},
	}
)

// New 创建一个独立的订阅渲染缓存实例。
func New(maxEntries int, ttl time.Duration) *Cache {
	if maxEntries <= 0 {
		maxEntries = DefaultMaxEntries
	}
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	return &Cache{
		maxEntries:      maxEntries,
		ttl:             ttl,
		now:             time.Now,
		items:           make(map[string]*list.Element, maxEntries),
		lru:             list.New(),
		lastSeenVersion: cache.GetSubscriptionRenderVersion(),
	}
}

// TemplateFileSig 计算本地模板文件的指纹（path:mtimeUnixNano:size）。
// 若模板为远程 URL 或空字符串则原样返回稳定标识，文件不存在时返回 missing 标记。
func TemplateFileSig(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return "url:" + trimmed
	}
	info, err := os.Stat(trimmed)
	if err != nil {
		return trimmed + ":missing"
	}
	return fmt.Sprintf("%s:%d:%d", trimmed, info.ModTime().UnixNano(), info.Size())
}

func buildCacheKey(version uint64, k Key) string {
	ns := k.Namespace
	if ns == "" {
		ns = "normal"
	}
	var b strings.Builder
	b.Grow(len(ns) + len(k.ClientType) + len(k.TemplateSig) + len(k.Extra) + 32)
	b.WriteByte('v')
	b.WriteString(strconv.FormatUint(version, 10))
	b.WriteByte('|')
	b.WriteString(ns)
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(k.SubID))
	b.WriteByte('|')
	b.WriteString(k.ClientType)
	b.WriteByte('|')
	b.WriteString(k.TemplateSig)
	b.WriteByte('|')
	b.WriteString(k.Extra)
	return b.String()
}

func compressGzip(raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var buf bytes.Buffer
	buf.Grow(len(raw)/3 + 64)
	zw := gzipWriterPool.Get().(*gzip.Writer)
	zw.Reset(&buf)
	defer func() {
		zw.Reset(io.Discard)
		gzipWriterPool.Put(zw)
	}()
	if _, err := zw.Write(raw); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (c *Cache) purgeIfVersionChangedLocked(currentVersion uint64) {
	if currentVersion != c.lastSeenVersion {
		c.items = make(map[string]*list.Element, c.maxEntries)
		c.lru.Init()
		c.lastSeenVersion = currentVersion
	}
}

func (c *Cache) get(cacheKey string, currentVersion uint64) (*Entry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.purgeIfVersionChangedLocked(currentVersion)

	elem, ok := c.items[cacheKey]
	if !ok {
		return nil, false
	}
	item := elem.Value.(*lruItem)
	if item.entry == nil || item.entry.Version != currentVersion || c.now().Sub(item.entry.CreatedAt) > c.ttl {
		c.lru.Remove(elem)
		delete(c.items, cacheKey)
		return nil, false
	}
	c.lru.MoveToFront(elem)
	return item.entry, true
}

func (c *Cache) putIfCurrent(cacheKey string, entry *Entry) {
	if entry == nil {
		return
	}
	currentVersion := cache.GetSubscriptionRenderVersion()
	c.mu.Lock()
	defer c.mu.Unlock()

	c.purgeIfVersionChangedLocked(currentVersion)
	if entry.Version != currentVersion {
		return
	}

	if elem, ok := c.items[cacheKey]; ok {
		elem.Value.(*lruItem).entry = entry
		c.lru.MoveToFront(elem)
		return
	}

	if c.lru.Len() >= c.maxEntries {
		oldest := c.lru.Back()
		if oldest != nil {
			oldItem := oldest.Value.(*lruItem)
			delete(c.items, oldItem.key)
			c.lru.Remove(oldest)
		}
	}

	elem := c.lru.PushFront(&lruItem{key: cacheKey, entry: entry})
	c.items[cacheKey] = elem
}

// GetOrRender 优先命中缓存；未命中时通过 singleflight 合并同 Key 并发渲染并预压缩 Gzip。
// 返回值 hit 为 true 表示直接命中已有缓存条目。
func (c *Cache) GetOrRender(ctx context.Context, key Key, render RenderFunc) (*Entry, bool, error) {
	if render == nil {
		return nil, false, fmt.Errorf("subcache render function is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	ver := cache.GetSubscriptionRenderVersion()
	cacheKey := buildCacheKey(ver, key)
	if entry, ok := c.get(cacheKey, ver); ok {
		return entry, true, nil
	}

	ch := c.group.DoChan(cacheKey, func() (any, error) {
		// 双重检查，避免排队竞争下重复渲染
		if entry, ok := c.get(cacheKey, ver); ok {
			return entry, nil
		}
		renderCtx := context.WithoutCancel(ctx)
		res, err := render(renderCtx)
		if err != nil {
			return nil, err
		}

		rawCopy := make([]byte, len(res.Body))
		copy(rawCopy, res.Body)

		gzBody, err := compressGzip(rawCopy)
		if err != nil {
			gzBody = nil
		}

		entry := &Entry{
			ContentType: res.ContentType,
			RawBody:     rawCopy,
			GzipBody:    gzBody,
			CreatedAt:   c.now(),
			Version:     ver,
		}
		c.putIfCurrent(cacheKey, entry)
		return entry, nil
	})

	select {
	case <-ctx.Done():
		return nil, false, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, false, res.Err
		}
		entry, _ := res.Val.(*Entry)
		return entry, false, nil
	}
}

// Invalidate 递增全局渲染版本号并立即清空当前缓存释放内存。
func (c *Cache) Invalidate() {
	newVer := cache.BumpSubscriptionRenderVersion()
	c.mu.Lock()
	c.items = make(map[string]*list.Element, c.maxEntries)
	c.lru.Init()
	c.lastSeenVersion = newVer
	c.mu.Unlock()
}

// Len 返回当前缓存中的条目数。
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

// Stats 返回当前缓存统计。
func (c *Cache) Stats() CacheStats {
	return CacheStats{
		Entries:       c.Len(),
		RenderVersion: cache.GetSubscriptionRenderVersion(),
	}
}

// GetOrRender 使用全局默认渲染缓存（128 条 / 30s TTL）获取或渲染订阅内容。
func GetOrRender(ctx context.Context, key Key, render RenderFunc) (*Entry, bool, error) {
	return defaultCache.GetOrRender(ctx, key, render)
}

// Invalidate 使全局订阅渲染缓存立即失效并释放旧缓存内存。
func Invalidate() {
	defaultCache.Invalidate()
}

// ResetForTest 重置全局订阅渲染缓存（仅用于测试隔离）。
func ResetForTest() {
	defaultCache.Invalidate()
}

// Stats 返回全局订阅渲染缓存统计信息。
func Stats() CacheStats {
	return defaultCache.Stats()
}

// AcceptsGzip 检查请求是否通过 Accept-Encoding 接受 gzip 压缩（仅对 GET 请求返回 true，且尊重 q=0）。
func AcceptsGzip(r *http.Request) bool {
	if r == nil || r.Method != http.MethodGet {
		return false
	}
	for _, header := range r.Header.Values("Accept-Encoding") {
		for _, part := range strings.Split(header, ",") {
			token := strings.TrimSpace(part)
			if token == "" {
				continue
			}
			segments := strings.Split(token, ";")
			encoding := strings.ToLower(strings.TrimSpace(segments[0]))
			if encoding != "gzip" {
				continue
			}
			rejected := false
			for _, param := range segments[1:] {
				kv := strings.SplitN(strings.TrimSpace(param), "=", 2)
				if len(kv) == 2 && strings.EqualFold(strings.TrimSpace(kv[0]), "q") {
					q, err := strconv.ParseFloat(strings.TrimSpace(kv[1]), 64)
					if err == nil && q <= 0 {
						rejected = true
						break
					}
				}
			}
			if !rejected {
				return true
			}
		}
	}
	return false
}

func ensureVaryAcceptEncoding(h http.Header) {
	for _, existing := range h.Values("Vary") {
		for _, token := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "Accept-Encoding") {
				return
			}
		}
	}
	h.Add("Vary", "Accept-Encoding")
}

// WriteBytes 将渲染结果写入 HTTP 响应。
// 当请求方法为 GET 且 Accept-Encoding 接受 gzip 时，直接下发预压缩 GzipBody 并设置 Content-Encoding: gzip 与 Vary: Accept-Encoding；
// 否则输出原始 RawBody（HEAD 请求仅写头部不写响应体）。
func WriteBytes(w http.ResponseWriter, r *http.Request, entry *Entry) (int, error) {
	ensureVaryAcceptEncoding(w.Header())
	if entry == nil {
		return 0, nil
	}
	if entry.ContentType != "" && w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", entry.ContentType)
	}

	if r != nil && r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.Itoa(len(entry.RawBody)))
		return 0, nil
	}

	if AcceptsGzip(r) && len(entry.RawBody) > 0 {
		gzBody := entry.GzipBody
		if len(gzBody) == 0 {
			if compressed, err := compressGzip(entry.RawBody); err == nil && len(compressed) > 0 {
				gzBody = compressed
			}
		}
		if len(gzBody) > 0 {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Content-Length", strconv.Itoa(len(gzBody)))
			return w.Write(gzBody)
		}
	}

	w.Header().Set("Content-Length", strconv.Itoa(len(entry.RawBody)))
	return w.Write(entry.RawBody)
}
