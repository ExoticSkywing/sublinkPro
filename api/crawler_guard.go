package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// RobotsNoIndexHeader instructs search engines and link unfurlers not to index
// or archive any public page or subscription route.
const RobotsNoIndexHeader = "noindex, nofollow, noarchive"

// previewCrawlerKeywords lists lowercase User-Agent substrings for link-preview
// unfurlers (Discourse Onebox, IM/social cards) and search engine bots.
var previewCrawlerKeywords = []string{
	"discourse",
	"onebox",
	"telegrambot",
	"discordbot",
	"twitterbot",
	"slackbot",
	"facebookexternalhit",
	"facebot",
	"whatsapp",
	"micromessenger",
	"qq/",
	"baiduspider",
	"googlebot",
	"bingbot",
	"bytespider",
	"petalbot",
	"applebot",
	"embedly",
	"skypeuripreview",
	"linkedinbot",
	"vkshare",
	"pinterest",
	"redditbot",
	"iframely",
	"meta-externalagent",
	"meta-externalfetcher",
	"outbrain",
	"quora link preview",
	"bitlybot",
	"yandexbot",
	"duckduckbot",
	"sogou",
	"360spider",
	"yisouspider",
	"semrushbot",
	"ahrefsbot",
	"mj12bot",
	"dotbot",
	"gptbot",
	"claudebot",
	"perplexitybot",
	"ccbot",
	"dingtalkbot",
	"feishu",
	"lark",
	"wecom",
	"wxwork",
}

// proxyClientKeywords ensures known proxy clients are never misclassified as
// link-preview crawlers.
var proxyClientKeywords = []string{
	"clash",
	"mihomo",
	"loon",
	"shadowrocket",
	"surge",
	"stash",
	"quantumult",
	"sing-box",
	"singbox",
	"flclash",
	"bettbox",
	"v2ray",
	"karing",
	"hiddify",
	"neko",
	"egern",
	"surfboard",
	"v2box",
	"shadowsocks",
	"lemonvpn",
	"boxproxy",
	"nextin",
	"sfa",
	"sfi",
	"sfm",
	"streisand",
	"foxray",
	"happ",
	"potatso",
	"oneclick",
	"matsuri",
	"exclave",
}

// IsPreviewCrawlerUA reports whether ua matches a link-preview crawler or
// search bot that must receive a blank 404 instead of HTML or redirects.
func IsPreviewCrawlerUA(ua string) bool {
	lower := strings.ToLower(strings.TrimSpace(ua))
	if lower == "" {
		return false
	}
	for _, client := range proxyClientKeywords {
		if strings.Contains(lower, client) {
			return false
		}
	}
	for _, kw := range previewCrawlerKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// RejectSilentNotFound writes an empty 404 response with anti-indexing and
// no-store headers, aborting the Gin context so downstream logging middleware
// skips the blocked request.
func RejectSilentNotFound(c *gin.Context) {
	if c == nil {
		return
	}
	c.Header("X-Robots-Tag", RobotsNoIndexHeader)
	c.Header("Cache-Control", "no-store")
	c.AbortWithStatus(http.StatusNotFound)
}

// RejectPreviewCrawler intercepts link-preview crawlers and writes an empty 404
// with anti-indexing headers. Returns true if the request was aborted.
func RejectPreviewCrawler(c *gin.Context) bool {
	if c == nil || !IsPreviewCrawlerUA(c.GetHeader("User-Agent")) {
		return false
	}
	RejectSilentNotFound(c)
	return true
}
