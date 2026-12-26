package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	stdpath "path"
	"path/filepath"
	"strings"
	"sublink/api"
	"sublink/cache"
	"sublink/config"
	"sublink/database"
	"sublink/middlewares"
	"sublink/models"
	"sublink/node/protocol"
	"sublink/routers"
	"sublink/services"
	"sublink/services/cloudflared"
	"sublink/services/distribution"
	"sublink/services/geoip"
	"sublink/services/mihomo"
	"sublink/services/notifications"
	"sublink/services/purity"
	"sublink/services/scheduler"
	"sublink/services/sse"
	"sublink/services/telegram"
	"sublink/settings"
	"sublink/utils"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/metacubex/mihomo/constant"
)

//go:embed template
var Template embed.FS

//go:embed VERSION
var versionFile embed.FS

//go:embed skill-sublinkpro
var SkillFS embed.FS

var version string

// getContentType 根据文件扩展名返回对应的 MIME 类型
func getContentType(filePath string) string {
	ext := strings.ToLower(filepath.Ext(filePath))
	mimeTypes := map[string]string{
		".html":        "text/html; charset=utf-8",
		".css":         "text/css; charset=utf-8",
		".js":          "application/javascript; charset=utf-8",
		".json":        "application/json; charset=utf-8",
		".webmanifest": "application/manifest+json; charset=utf-8",
		".png":         "image/png",
		".jpg":         "image/jpeg",
		".jpeg":        "image/jpeg",
		".gif":         "image/gif",
		".svg":         "image/svg+xml",
		".ico":         "image/x-icon",
		".woff":        "font/woff",
		".woff2":       "font/woff2",
		".ttf":         "font/ttf",
		".eot":         "application/vnd.ms-fontobject",
	}
	if contentType, ok := mimeTypes[ext]; ok {
		return contentType
	}
	return "application/octet-stream"
}

const robotsTxtBody = "User-agent: *\nDisallow: /\n"

// serveRobotsTxt 返回禁止所有爬虫抓取的 robots.txt 响应。
func serveRobotsTxt(c *gin.Context) {
	c.Header("X-Robots-Tag", api.RobotsNoIndexHeader)
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "text/plain; charset=utf-8", []byte(robotsTxtBody))
}

// registerRobotsRoute 挂载根目录 robots.txt 路由，确保无论站点路径或构建模式都稳定返回。
func registerRobotsRoute(r *gin.Engine) {
	r.GET("/robots.txt", serveRobotsTxt)
	r.HEAD("/robots.txt", serveRobotsTxt)
}

// registerFrontendStaticRoutes 挂载根路径 Stealth 404、静态资源目录和可选自定义 basePath 入口。
func registerFrontendStaticRoutes(r *gin.Engine, staticRoot fs.FS, webBasePath string) {
	// 无论 webBasePath 是否为空，根目录始终返回 Stealth 404
	r.GET("/", serveStealth404HTML)
	r.HEAD("/", serveStealth404HTML)

	if staticRoot == nil {
		return
	}

	staticFiles, err := fs.Sub(staticRoot, "static")
	if err != nil {
		utils.Error("加载静态文件失败: %v", err)
		return
	}

	base := normalizeStealthWebBasePath(webBasePath)

	// 创建注入配置的 index.html 处理函数
	serveIndexHTML := func(c *gin.Context) {
		if api.RejectPreviewCrawler(c) {
			return
		}
		data, err := fs.ReadFile(staticFiles, "index.html")
		if err != nil {
			_ = c.Error(err)
			return
		}
		servePublicHTML(c, data, "text/html; charset=utf-8", base)
	}

	// 静态资源始终挂载到根路径
	// 因为 Vite 构建后的 index.html 中资源路径是绝对的（/assets/xxx）
	if assetsFiles, err := fs.Sub(staticFiles, "assets"); err == nil {
		mountStaticFSWithCacheControl(r, "/assets", assetsFiles, "public, max-age=31536000, immutable")
	}
	if imagesFiles, err := fs.Sub(staticFiles, "images"); err == nil {
		mountStaticFSWithCacheControl(r, "/images", imagesFiles, "public, max-age=86400")
	}

	// 自定义 basePath 入口（带斜杠和不带斜杠）
	if base != "" {
		r.GET(base, serveIndexHTML)
		r.GET(base+"/", serveIndexHTML)
	}
}

// mountStaticFSWithCacheControl 挂载静态资源目录并为命中的静态文件设置 Cache-Control 响应头。
// 文件不存在或访问目录时不设置长缓存头，直接返回 Stealth 404（保持 no-store）。
func mountStaticFSWithCacheControl(r *gin.Engine, relativePath string, fsys fs.FS, cacheControl string) {
	httpFS := http.FS(fsys)
	fileServer := http.StripPrefix(relativePath, http.FileServer(httpFS))
	handler := func(c *gin.Context) {
		filePath := c.Param("filepath")
		f, err := httpFS.Open(filePath)
		if err != nil {
			serveStealth404HTML(c)
			return
		}
		info, statErr := f.Stat()
		_ = f.Close()
		if statErr != nil || info.IsDir() {
			serveStealth404HTML(c)
			return
		}
		if cacheControl != "" {
			c.Header("Cache-Control", cacheControl)
		}
		fileServer.ServeHTTP(c.Writer, c.Request)
	}
	pattern := stdpath.Join(relativePath, "/*filepath")
	r.GET(pattern, handler)
	r.HEAD(pattern, handler)
}

// registerWebNoRoute 挂载 SPA 回退与静态文件兜底路由，非管理后台路径统一返回 Stealth 404。
func registerWebNoRoute(r *gin.Engine, staticRoot fs.FS, webBasePath string) {
	base := normalizeStealthWebBasePath(webBasePath)

	r.NoRoute(func(c *gin.Context) {
		if api.RejectPreviewCrawler(c) {
			return
		}
		origPath := c.Request.URL.Path

		// API 请求直接返回 404
		if strings.HasPrefix(origPath, "/api/") {
			c.JSON(http.StatusNotFound, gin.H{"error": "API route not found"})
			return
		}

		// 订阅请求（/c/、/d/、/paraspace/）由路由处理，这里不应该到达
		// 如果到达这里说明订阅链接无效
		if strings.HasPrefix(origPath, "/c/") || strings.HasPrefix(origPath, "/d/") || strings.HasPrefix(origPath, "/paraspace/") {
			c.JSON(http.StatusNotFound, gin.H{"error": "Subscription not found"})
			return
		}

		relPath := origPath
		// 如果设置了 webBasePath，检查路径是否在 basePath 下
		// 注意：/assets/ 和 /images/ 由 StaticFS 处理，不会到达这里
		if base != "" {
			// 不在 basePath 下的请求返回 Stealth 404（站点隐藏）
			if !strings.HasPrefix(origPath, base+"/") && origPath != base {
				// 允许访问根路径下的静态文件（sw.js, manifest.webmanifest 等）
				// 这些文件需要在根路径下才能让 PWA 正常工作
				if !isRootStaticFile(origPath) {
					serveStealth404HTML(c)
					return
				}
			} else {
				// 去掉 basePath 前缀，得到相对路径
				relPath = strings.TrimPrefix(origPath, base)
			}
		}

		// 生产环境：尝试从 embed 文件系统提供精确静态文件（显式禁止直接读取 index.html）
		if staticRoot != nil {
			staticFiles, err := fs.Sub(staticRoot, "static")
			if err != nil {
				c.String(http.StatusInternalServerError, "Internal Server Error")
				return
			}

			cleanRel := stdpath.Clean("/" + relPath)
			filePath := strings.TrimPrefix(cleanRel, "/")

			// 禁止直接请求 /index.html（或 <basePath>/index.html）绕过路由白名单
			if strings.EqualFold(filePath, "index.html") {
				serveStealth404HTML(c)
				return
			}

			if filePath != "" {
				// 尝试读取请求的文件
				data, err := fs.ReadFile(staticFiles, filePath)
				if err == nil {
					// 文件存在，根据扩展名设置 Content-Type
					contentType := getContentType(filePath)
					// Service Worker 特殊处理
					if filePath == "sw.js" {
						c.Header("Service-Worker-Allowed", "/")
						c.Header("Cache-Control", "no-cache, no-store, must-revalidate")
					}
					// 如果是 HTML 文件，注入配置
					if strings.HasSuffix(filePath, ".html") {
						servePublicHTML(c, data, contentType, base)
					} else if filePath == "manifest.webmanifest" {
						// PWA manifest 特殊处理：修改 start_url
						manifest := injectBasePathToManifest(string(data), base)
						c.Data(http.StatusOK, contentType, []byte(manifest))
					} else {
						c.Data(http.StatusOK, contentType, data)
					}
					return
				}
			}

			// 仅允许管理后台 SPA 路径回退到 index.html
			if !isAllowedAdminSPAPath(origPath, base) {
				serveStealth404HTML(c)
				return
			}

			// 文件不存在且属于允许的后台 SPA 路由，返回 index.html (SPA fallback)
			data, err := fs.ReadFile(staticFiles, "index.html")
			if err != nil {
				serveStealth404HTML(c)
				return
			}
			servePublicHTML(c, data, "text/html; charset=utf-8", base)
		} else {
			// 开发环境 fallback：同样执行管理后台 SPA 路径白名单拦截
			if !isAllowedAdminSPAPath(origPath, base) {
				serveStealth404HTML(c)
				return
			}
			c.Header("X-Robots-Tag", api.RobotsNoIndexHeader)
			c.File("./static/index.html")
		}
	})
}

// servePublicHTML 向正常浏览器输出注入前端配置的 HTML，并对链接预览爬虫返回空 404。
func servePublicHTML(c *gin.Context, data []byte, contentType string, basePath string) {
	if api.RejectPreviewCrawler(c) {
		return
	}
	c.Header("X-Robots-Tag", api.RobotsNoIndexHeader)
	c.Header("Cache-Control", "no-cache, no-store, must-revalidate")
	html := injectConfigToHTML(string(data), basePath)
	c.Data(http.StatusOK, contentType, []byte(html))
}

// injectConfigToHTML 在 HTML 的 <head> 中注入前端配置脚本
// 配置通过 window.__APP_CONFIG__ 暴露给前端
func injectConfigToHTML(html string, basePath string) string {
	// 构建配置脚本
	configScript := fmt.Sprintf(`<script>window.__APP_CONFIG__={basePath:"%s"}</script>`, basePath)
	// 在 <head> 标签后注入
	return strings.Replace(html, "<head>", "<head>\n  "+configScript, 1)
}

// injectBasePathToManifest 修改 PWA manifest 中的 start_url
// 确保从主屏幕启动时导航到正确的路径
func injectBasePathToManifest(manifest string, basePath string) string {
	base := normalizeStealthWebBasePath(basePath)
	if base == "" {
		return manifest
	}
	// 将 "start_url":"/admin" 替换为 "start_url":"/basePath/admin"
	adminStartURL := fmt.Sprintf(`"start_url":"%s/admin"`, base)
	result := strings.Replace(manifest, `"start_url":"/admin"`, adminStartURL, 1)
	result = strings.Replace(result, `"start_url": "/admin"`, adminStartURL, 1)
	// 保留旧版 "start_url":"/" 回退替换兼容
	rootStartURL := fmt.Sprintf(`"start_url":"%s/"`, base)
	result = strings.Replace(result, `"start_url":"/"`, rootStartURL, 1)
	result = strings.Replace(result, `"start_url": "/"`, rootStartURL, 1)
	return result
}

// isRootStaticFile 检查路径是否为根路径下的必要静态文件
// 这些文件需要在根路径下才能让 PWA 和其他功能正常工作
func isRootStaticFile(path string) bool {
	// PWA 相关文件（精确匹配）
	// 注：favicon.ico 在 /images/ 目录下，通过 /images StaticFS 挂载
	rootFiles := []string{
		"/sw.js",
		"/registerSW.js",
		"/manifest.webmanifest",
		"/icon-192.png",
		"/icon-512.png",
	}
	for _, f := range rootFiles {
		if path == f {
			return true
		}
	}
	// workbox 运行时文件（前缀匹配）
	if strings.HasPrefix(path, "/workbox-") && strings.HasSuffix(path, ".js") {
		return true
	}
	return false
}

func Templateinit() {
	// 设置template路径
	// 检查目录是否创建
	subFS, err := fs.Sub(Template, "template")
	if err != nil {
		utils.Error("加载内嵌模板失败: %v", err)
		return
	}
	entries, err := fs.ReadDir(subFS, ".")
	if err != nil {
		utils.Error("读取模板目录失败: %v", err)
		return
	}
	// 创建template目录
	_, err = os.Stat("./template")
	if os.IsNotExist(err) {
		err = os.Mkdir("./template", 0666)
		if err != nil {
			utils.Error("创建模板目录失败: %v", err)
			return
		}
	}
	// 写入默认模板
	for _, entry := range entries {
		_, err := os.Stat("./template/" + entry.Name())
		// 如果文件不存在则写入默认模板
		if os.IsNotExist(err) {
			data, err := fs.ReadFile(subFS, entry.Name())
			if err != nil {
				utils.Error("读取模板文件失败: %v", err)
				continue
			}
			err = os.WriteFile("./template/"+entry.Name(), data, 0666)
			if err != nil {
				utils.Error("写入模板文件失败: %v", err)
			}
		}
	}

	// 内嵌模板写入文件系统后，立即补齐缺失的模板元数据，
	// 避免首次启动时因为迁移先于模板落盘而遗漏 surge.conf 的类别。
	if err := models.MigrateTemplatesFromFiles("./template"); err != nil {
		utils.Error("同步模板元数据失败: %v", err)
	}
}

func main() {
	// 定义命令行参数
	var (
		showVersion bool
		port        int
		dsn         string
		dbPath      string
		logPath     string
		logLevel    string
		configFile  string
	)

	// 全局参数
	flag.BoolVar(&showVersion, "version", false, "显示版本号")
	flag.BoolVar(&showVersion, "v", false, "显示版本号 (简写)")
	flag.IntVar(&port, "port", 0, "服务端口 (覆盖配置文件和环境变量)")
	flag.IntVar(&port, "p", 0, "服务端口 (简写)")
	flag.StringVar(&dsn, "dsn", "", "数据库 DSN (支持 sqlite/mysql/postgres)")
	flag.StringVar(&dbPath, "db", "", "本地数据目录 / SQLite 默认数据库目录")
	flag.StringVar(&logPath, "log", "", "日志目录路径")
	flag.StringVar(&logLevel, "log-level", "", "日志等级 (debug/info/warn/error/fatal)")
	flag.StringVar(&configFile, "config", "", "配置文件名 (相对于本地数据目录)")
	flag.StringVar(&configFile, "c", "", "配置文件名 (简写)")

	// 获取版本号
	version = "dev"
	versionData, err := versionFile.ReadFile("VERSION")
	if err == nil {
		version = strings.TrimSpace(string(versionData))
	}

	// 处理子命令
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "setting":
			// 用户设置子命令
			settingCmd := flag.NewFlagSet("setting", flag.ExitOnError)
			var username, password string
			settingCmd.StringVar(&username, "username", "", "设置账号")
			settingCmd.StringVar(&password, "password", "", "设置密码")
			settingCmd.StringVar(&dsn, "dsn", "", "数据库 DSN (支持 sqlite/mysql/postgres)")
			settingCmd.StringVar(&dbPath, "db", "", "本地数据目录 / SQLite 默认数据库目录")
			settingCmd.StringVar(&logPath, "log", "", "日志目录路径")
			settingCmd.StringVar(&logLevel, "log-level", "", "日志等级 (debug/info/warn/error/fatal)")
			settingCmd.StringVar(&configFile, "config", "", "配置文件名")
			settingCmd.StringVar(&configFile, "c", "", "配置文件名 (简写)")
			if err := settingCmd.Parse(os.Args[2:]); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}

			// 初始化数据库目录和数据库
			if err := initDatabase(dsn, dbPath, logPath, logLevel, configFile, port); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}

			utils.Info("重置用户: %s", username)
			settings.ResetUser(username, password)
			return

		case "run":
			// 运行子命令
			runCmd := flag.NewFlagSet("run", flag.ExitOnError)
			runCmd.IntVar(&port, "port", 0, "服务端口")
			runCmd.IntVar(&port, "p", 0, "服务端口 (简写)")
			runCmd.StringVar(&dsn, "dsn", "", "数据库 DSN (支持 sqlite/mysql/postgres)")
			runCmd.StringVar(&dbPath, "db", "", "本地数据目录 / SQLite 默认数据库目录")
			runCmd.StringVar(&logPath, "log", "", "日志目录路径")
			runCmd.StringVar(&logLevel, "log-level", "", "日志等级 (debug/info/warn/error/fatal)")
			runCmd.StringVar(&configFile, "config", "", "配置文件名")
			runCmd.StringVar(&configFile, "c", "", "配置文件名 (简写)")
			if err := runCmd.Parse(os.Args[2:]); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}

			if err := initDatabase(dsn, dbPath, logPath, logLevel, configFile, port); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			Run()
			return

		case "version", "-version", "--version", "-v":
			fmt.Println(version)
			return

		case "help", "-help", "--help", "-h":
			printHelp()
			return
		}
	}

	// 解析全局参数
	flag.Parse()

	if showVersion {
		fmt.Println(version)
		return
	}

	// 默认运行模式
	if err := initDatabase(dsn, dbPath, logPath, logLevel, configFile, port); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	Run()
}

// initDatabase 初始化数据库和配置
func initDatabase(dsn, dbPath, logPath, logLevel, configFile string, port int) error {
	// 设置命令行配置
	cmdCfg := &config.CommandLineConfig{
		Port:       port,
		DSN:        dsn,
		DBPath:     dbPath,
		LogPath:    logPath,
		LogLevel:   logLevel,
		ConfigFile: configFile,
	}
	config.SetCommandLineConfig(cmdCfg)

	// 先确保默认本地数据目录存在，以便初始化配置文件
	ensureDir(config.GetDBPath())

	// 初始化旧配置文件（向后兼容）
	models.ConfigInit()

	// 先加载基础配置，使配置文件中的 dsn/db_path/log_path 能参与启动
	config.LoadBootstrap()

	// 确保运行时需要的本地目录存在
	ensureDir(config.GetDBPath())
	ensureDir(config.GetLogPath())

	// 初始化数据库
	if err := database.Init(); err != nil {
		return err
	}
	if database.DB == nil {
		return fmt.Errorf("数据库初始化失败")
	}

	// 执行数据库迁移
	if err := models.RunMigrations(); err != nil {
		return err
	}
	if err := database.EnsurePerformanceIndexes(database.DB); err != nil {
		return fmt.Errorf("初始化数据库性能索引: %w", err)
	}
	if err := distribution.New(database.DB, "").Migrate(); err != nil {
		return fmt.Errorf("初始化分发业务: %w", err)
	}

	// 初始化敏感配置访问器
	models.InitSecretAccessors()

	// 迁移旧配置中的敏感数据到数据库
	config.MigrateFromOldConfig()

	// 加载完整配置
	config.Load()
	return nil
}

// ensureDir 确保目录存在
func ensureDir(path string) {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := os.MkdirAll(path, 0755); err != nil {
			utils.Error("创建目录失败 %s: %v", path, err)
		}
	}
}

// printHelp 打印帮助信息
func printHelp() {
	fmt.Println(`SublinkPro - 代理订阅管理与转换工具

使用方法:
  sublinkpro [命令] [选项]

命令:
  run           启动服务
  setting       用户设置
  version       显示版本号
  help          显示帮助信息

全局选项:
  -p, --port      服务端口 (默认: 8000)
  --dsn           数据库 DSN (支持 sqlite/mysql/postgres)
  -db             本地数据目录 / SQLite 默认数据库目录 (默认: ./db)
  -log            日志目录路径 (默认: ./logs)
  --log-level     日志等级 (debug/info/warn/error/fatal, 默认: info)
  -c, --config    配置文件名 (默认: config.yaml)
  -v, --version   显示版本号

环境变量:
  SUBLINK_PORT               服务端口
  SUBLINK_DSN                数据库 DSN (优先于 db_path，支持 sqlite/mysql/postgres)
  SUBLINK_DB_PATH            本地数据目录 / SQLite 默认数据库目录
  SUBLINK_LOG_PATH           日志目录路径
  SUBLINK_LOG_LEVEL          日志等级 (debug/info/warn/error/fatal)
  SUBLINK_JWT_SECRET         JWT签名密钥 (可选，自动生成)
  SUBLINK_API_ENCRYPTION_KEY API加密密钥 (可选，自动生成)
  SUBLINK_EXPIRE_DAYS        Token过期天数 (默认: 14)
  SUBLINK_LOGIN_FAIL_COUNT   登录失败次数限制 (默认: 5)
  SUBLINK_LOGIN_FAIL_WINDOW  登录失败窗口时间(分钟) (默认: 1)
  SUBLINK_LOGIN_BAN_DURATION 登录封禁时间(分钟) (默认: 10)
  SUBLINK_WEB_BASE_PATH      前端访问基础路径 (站点隐藏)
  SUBLINK_ADMIN_PASSWORD     初始管理员密码 (首次启动时设置)

配置优先级:
  命令行参数 > 环境变量 > 配置文件 > 数据库 > 默认值

示例:
  sublinkpro                           # 使用默认配置启动
  sublinkpro run -p 9000               # 指定端口启动
  sublinkpro run --log-level debug     # 开启调试日志
  sublinkpro run --db /data            # 指定本地数据目录
  sublinkpro run --dsn "sqlite:///data/sublink.db"
  sublinkpro run --dsn "mysql://user:pass@tcp(127.0.0.1:3306)/sublink?charset=utf8mb4&parseTime=True&loc=Local"
  sublinkpro run --dsn "postgres://user:pass@127.0.0.1:5432/sublink?sslmode=disable"
  sublinkpro setting -username admin -password newpass  # 重置用户`)
}

func Run() {
	// 获取配置
	cfg := config.Get()
	port := cfg.Port

	// 初始化日志系统
	utils.InitLogger(cfg.LogPath, cfg.LogLevel)

	// 演示模式启动提示
	if models.IsDemoMode() {
		utils.Info("🎭 ================================================")
		utils.Info("🎭 系统正在演示模式下运行")
		utils.Info("🎭 数据库: 内存模式（重启后数据丢失）")
		utils.Info("🎭 定时任务: 已禁用")
		utils.Info("🎭 敏感操作: 已禁用")
		utils.Info("🎭 ================================================")
	}

	// 打印版本信息
	utils.Info("启动 SublinkPro 版本: %s", version)
	utils.Info("日志等级: %s", utils.GetLogLevel())

	// 初始化gin框架
	r := gin.New()
	r.Use(gin.LoggerWithConfig(gin.LoggerConfig{Skip: func(c *gin.Context) bool {
		return strings.HasPrefix(c.Request.URL.Path, "/d/")
	}}), gin.Recovery(), middlewares.GzipMiddleware())
	r.RemoteIPHeaders = []string{"X-Real-IP", "X-Forwarded-For"}
	trustedProxies := cfg.TrustedProxies
	if len(trustedProxies) == 0 {
		trustedProxies = nil
	}
	if err := r.SetTrustedProxies(trustedProxies); err != nil {
		utils.Warn("设置 Gin trusted proxies 失败: %v", err)
	} else if len(trustedProxies) == 0 {
		utils.Warn("Gin trusted proxies 已禁用，客户端 IP 将直接使用连接源地址")
	} else {
		utils.Info("Gin trusted proxies: %s", strings.Join(trustedProxies, ", "))
	}
	// 初始化模板
	Templateinit()

	// 初始化代理客户端函数
	utils.GetMihomoAdapterFunc = func(nodeLink string) (constant.Proxy, error) {
		return mihomo.GetMihomoAdapter(nodeLink)
	}
	utils.GetBestProxyNodeFunc = func() (string, string, error) {
		node, err := models.GetBestProxyNode()
		if err != nil {
			return "", "", err
		}
		if node == nil {
			return "", "", nil
		}
		return node.Link, node.Name, nil
	}

	// 初始化 GeoIP 数据库
	if err := geoip.InitGeoIP(); err != nil {
		utils.Warn("初始化 GeoIP 数据库失败: %v", err)
	}

	// 启动时不自动静默外联下载 GeoIP 数据库；如需更新可由管理员在后台手动触发
	if !geoip.IsAvailable() {
		utils.Warn("GeoIP 数据库不可用，可在管理后台手动配置下载")
	}

	// 启动 AccessKey 清理定时任务
	models.StartAccessKeyCleanupScheduler()

	// 启动SSE服务
	go sse.GetSSEBroker().Listen()

	// 初始化并启动定时任务管理器（演示模式下跳过）
	var sch *scheduler.SchedulerManager
	if !models.IsDemoMode() {
		sch = scheduler.GetSchedulerManager()
		sch.Start()
	}

	if err := models.InitNodeCache(); err != nil {
		utils.Error("加载节点到缓存失败: %v", err)
	}
	if err := models.InitSettingCache(); err != nil {
		utils.Error("加载系统设置到缓存失败: %v", err)
	}
	if err := models.InitUserCache(); err != nil {
		utils.Error("加载用户到缓存失败: %v", err)
	}
	if err := models.InitScriptCache(); err != nil {
		utils.Error("加载脚本到缓存失败: %v", err)
	}
	if err := models.InitAirportCache(); err != nil {
		utils.Error("加载机场到缓存失败: %v", err)
	}
	if err := models.InitCountryRuleCache(); err != nil {
		utils.Error("加载国家规则到缓存失败: %v", err)
	}
	if err := models.InitGroupAirportSortCache(); err != nil {
		utils.Error("加载分组机场排序到缓存失败: %v", err)
	}
	if err := models.InitAccessKeyCache(); err != nil {
		utils.Error("加载AccessKey到缓存失败: %v", err)
	}
	if err := models.InitNodeCheckProfileCache(); err != nil {
		utils.Error("加载节点检测策略到缓存失败: %v", err)
	}
	if err := models.InitSubLogsCache(); err != nil {
		utils.Error("加载订阅日志到缓存失败: %v", err)
	}
	if err := models.InitSubcriptionCache(); err != nil {
		utils.Error("加载订阅到缓存失败: %v", err)
	}
	if err := models.InitTemplateCache(); err != nil {
		utils.Error("加载模板到缓存失败: %v", err)
	}
	// 初始化模板内容缓存
	cache.InitTemplateContentCache()
	if err := models.InitTagCache(); err != nil {
		utils.Error("加载标签到缓存失败: %v", err)
	}
	if err := models.InitTagRuleCache(); err != nil {
		utils.Error("加载标签规则到缓存失败: %v", err)
	}
	// 设置标签组标签查询回调（用于节点重命名的 $TagGroup(xxx) 变量）
	utils.SetTagGroupTagsFunc(models.GetTagNamesByGroupName)
	if err := models.InitTaskCache(); err != nil {
		utils.Error("加载任务到缓存失败: %v", err)
	}
	if err := models.InitIPInfoCache(); err != nil {
		utils.Error("加载IP信息到缓存失败: %v", err)
	}
	if err := models.InitHostCache(); err != nil {
		utils.Error("加载Host到缓存失败: %v", err)
	}
	if err := models.InitSubscriptionShareCache(); err != nil {
		utils.Error("加载订阅分享到缓存失败: %v", err)
	}
	if err := models.InitDecoyRulesCache(); err != nil {
		utils.Error("加载诱饵分流规则到缓存失败: %v", err)
	}
	if err := models.InitChainRuleCache(); err != nil {
		utils.Error("加载链式代理规则到缓存失败: %v", err)
	}

	// 根据页面保存的配置自动启动 Cloudflare Tunnel。
	cloudflared.AutoStart()

	// 注册Host变更回调：当Host模块数据变更时自动同步到mihomo resolver
	// 这样所有使用代理的功能（测速、订阅导入、Telegram等）都遵循Host设置
	models.RegisterHostChangeCallback(func() {
		if err := mihomo.SyncHostsFromDB(); err != nil {
			utils.Warn("Host变更同步到mihomo失败: %v", err)
		}
	})
	// 首次同步Host配置到mihomo resolver
	if err := mihomo.SyncHostsFromDB(); err != nil {
		utils.Warn("初始化Host同步到mihomo失败: %v", err)
	}

	// 初始化去重字段元数据缓存（通过反射扫描协议结构体和Node模型）
	protocol.InitProtocolMeta()
	utils.SetProtocolLinkFuncs(protocol.GetProtocolLabelFromLink, protocol.RenameNodeLink)
	models.InitNodeFieldsMeta()

	// 初始化任务管理器
	services.InitTaskManager()

	// 初始化 scheduler 包的依赖（必须在 InitTaskManager 之后）
	services.InitSchedulerDependencies()

	// 非阻塞初始化 Purity Engine v2（秒读本地 CIDR 雷达快照并启动 24 小时后台刷新）
	purity.InitPurityEngine()

	// 初始化 Telegram 机器人 (异步)
	go func() {
		utils.Debug("正在异步初始化 Telegram 机器人...")
		if err := telegram.InitBot(); err != nil {
			utils.Warn("初始化 Telegram 机器人失败: %v", err)
		}
	}()

	// 设置 Telegram 服务包装器和 SSE 通知函数
	services.InitTelegramWrapper()
	notifications.RegisterTelegramSender(telegram.SendNotification)

	// 注册异步通知派发器（webhook / telegram），启动后 Publish 才会触发外部推送
	notifications.RegisterAsyncDispatcher(notifications.TriggerWebhook)
	notifications.RegisterAsyncDispatcher(notifications.TriggerTelegram)

	// 从数据库加载定时任务（演示模式下跳过）
	if !models.IsDemoMode() && sch != nil {
		err := sch.LoadFromDatabase()
		if err != nil {
			utils.Error("加载定时任务失败: %v", err)
		}
	}

	// 演示模式：初始化演示数据
	if models.IsDemoMode() {
		models.InitDemoData()
	}
	// 安装中间件

	// 获取前端基础路径配置
	webBasePath := config.GetWebBasePath()
	if webBasePath != "" {
		utils.Info("前端基础路径: %s", webBasePath)
	}

	// 始终返回禁止收录的 robots.txt
	registerRobotsRoute(r)

	// 挂载根路径 Stealth 404 及内嵌静态资源路由
	registerFrontendStaticRoutes(r, StaticFiles, webBasePath)
	// 注册路由
	routers.User(r)
	routers.AccessKey(r)
	routers.Subcription(r)
	routers.Nodes(r)
	routers.Clients(r)
	routers.Total(r)
	routers.Templates(r)
	routers.Version(r, version)
	routers.Backup(r)
	routers.Skill(r, SkillFS)
	routers.Script(r)
	routers.SSE(r)
	routers.Settings(r)
	routers.Tag(r)
	routers.Tasks(r)
	routers.GeoIP(r)
	routers.Host(r)
	routers.Share(r)
	routers.Decoy(r)
	routers.Distribution(r)
	routers.Airport(r)
	routers.GroupSort(r)
	routers.NodeCheck(r)
	routers.CountryRule(r)

	// 处理前端路由 (SPA History Mode) 和静态文件
	// 必须在所有 backend 路由注册之后注册
	registerWebNoRoute(r, StaticFiles, webBasePath)

	server := &http.Server{
		Addr:    fmt.Sprintf("0.0.0.0:%d", port),
		Handler: r,
	}
	shutdownCtx, stopSignal := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignal()

	go func() {
		<-shutdownCtx.Done()
		utils.Info("收到退出信号，正在停止后台服务")
		if err := cloudflared.DefaultManager().Shutdown(); err != nil {
			utils.Warn("停止 cloudflared 失败: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			utils.Warn("HTTP 服务关闭失败: %v", err)
		}
	}()

	// 启动服务
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		utils.Fatal("服务启动失败: %v", err)
	}
}
