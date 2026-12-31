package main

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/oauth"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/pkg/wsmanager"
	"github.com/QuantumNous/new-api/relay"
	"github.com/QuantumNous/new-api/relay/channel/novelai"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	kitutil "github.com/QuantumNous/new-api/relaykit/relayconvert/kitutil"
	"github.com/QuantumNous/new-api/router"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/service/fingerprint"
	_ "github.com/QuantumNous/new-api/setting/performance_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
	"github.com/joho/godotenv"

	_ "net/http/pprof"
)

//go:embed web/dist
var buildFS embed.FS

//go:embed web/dist/index.html
var indexPage []byte

func main() {
	if len(os.Args) > 1 && os.Args[1] == "plugin" {
		os.Exit(jsplugin.RunCLI(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "fingerprint" {
		os.Exit(fingerprint.RunKeysCLI(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "invite-commission" {
		os.Exit(service.RunInviteCommissionCLI(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "log-index" {
		os.Exit(service.RunLogIndexCLI(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "log-ip-clear" {
		os.Exit(service.RunLogIpClearCLI(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "outage-refund" {
		os.Exit(service.RunOutageRefundCLI(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "empty-refund" {
		os.Exit(service.RunEmptyRefundCLI(os.Args[2:], os.Stdout, os.Stderr))
	}
	startTime := time.Now()
	kitutil.SetLogging(common.SysLog, func(message string) {
		logger.LogError(nil, message)
	})
	kitutil.SetSystemErrorLogging(common.SysError)

	err := InitResources()
	if err != nil {
		common.FatalLog(common.LogText("failed to initialize resources: %s", err.Error()))
		return
	}

	// Only here: a maintenance command writes at once, because nothing would
	// write what it queues.
	common.BatchUpdateEnabled = os.Getenv("BATCH_UPDATE_ENABLED") == "true"

	common.SysLog(common.LogText("New API %s started", common.Version))
	if os.Getenv("GIN_MODE") != "debug" {
		gin.SetMode(gin.ReleaseMode)
	}
	if common.DebugEnabled {
		common.SysLog(common.LogText("running in debug mode"))
	}

	kitutil.Debug.Store(common.DebugEnabled)

	defer func() {
		err := model.CloseDB()
		if err != nil {
			common.FatalLog(common.LogText("failed to close database: %s", err.Error()))
		}
	}()

	if common.RedisEnabled {
		// for compatibility with old versions
		common.MemoryCacheEnabled = true
	}
	if common.MemoryCacheEnabled {
		common.SysLog(common.LogText("memory cache enabled"))
		common.SysLog(common.LogText("sync frequency: %d seconds", common.SyncFrequency))

		// Add panic recovery and retry for InitChannelCache
		func() {
			defer func() {
				if r := recover(); r != nil {
					common.SysLog(common.LogText("InitChannelCache panic: %v, retrying once", r))
					// Retry once
					_, _, fixErr := model.FixAbility()
					if fixErr != nil {
						common.FatalLog(common.LogText("InitChannelCache failed: %s", fixErr.Error()))
					}
				}
			}()
			model.InitChannelCache()
		}()

		go model.SyncChannelCache(common.SyncFrequency)
	}
	// Selection from the database reads Gemini channels in free key mode only
	// while the free key limiter is active; a stored one activates it now.
	model.InitGeminiFreeKeyLimiter()
	// Reads the limits of all channels. The first request would do it while it
	// holds the lock that every selection of a channel needs.
	model.ChannelQuotaExhaustion(0)
	wsmanager.StartSubscriber(context.Background())

	// Warm pricing after channel cache initialization so Advanced Custom
	// endpoint inference can read cached route settings on first request.
	model.GetPricing()

	// The first plugin sync finishes before the server accepts requests, so no
	// request runs without the uploaded plugins.
	controller.SyncTaskPluginsOnce()

	// Every node reloads a topic within seconds of a write to it on any node.
	// The periodic reloads below stay for writes that do not bump a topic.
	service.RegisterSyncTopic(model.SyncTopicOptions, func(context.Context) error { return model.LoadOptionsFromDatabase() })
	if common.MemoryCacheEnabled || common.IsMasterNode {
		service.RegisterSyncTopic(model.SyncTopicChannels, func(ctx context.Context) error {
			if common.MemoryCacheEnabled {
				// A failed read leaves the topic unapplied: the next tick reads again.
				if err := model.ReloadChannelCache(); err != nil {
					return err
				}
			}
			return service.ScanScheduledPlugins(ctx)
		})
	}
	service.RegisterSyncTopic(model.SyncTopicAuthz, func(context.Context) error { return authz.ReloadPolicy() })
	service.RegisterSyncTopic(model.SyncTopicPlugins, controller.SyncTaskPluginsOnceContext)
	service.RegisterSyncTopic(model.SyncTopicOAuthProviders, func(context.Context) error { return oauth.LoadCustomProviders() })
	service.RegisterSyncTopic(model.SyncTopicModels, func(context.Context) error {
		model.RefreshPricing()
		return nil
	})
	if !common.RedisEnabled {
		// With Redis every node shares the plan cache.
		service.RegisterSyncTopic(model.SyncTopicSubscriptionPlans, func(context.Context) error { return model.PurgeSubscriptionPlanCache() })
	}
	// The users whose detailed logs root switched on
	if err := model.LoadRequestDetailUsers(); err != nil {
		common.SysError(common.LogText("detailed logs: failed to read whose requests are recorded, trying again in a few seconds: %v", err))
		service.SyncTopicLoadFailed(model.SyncTopicRequestDetails, err)
	}
	service.RegisterSyncTopic(model.SyncTopicRequestDetails, func(context.Context) error { return model.LoadRequestDetailUsers() })
	service.StartNodeSync()

	// 热更新配置
	go model.SyncOptions(common.SyncFrequency)
	go controller.SyncTaskPlugins()

	// 周期性重载授权策略，保证多节点/多 master 部署下权限变更能传播到每个实例
	go authz.StartPolicySync(common.SyncFrequency)

	// 数据看板
	model.StartQuotaDataUpdater()
	service.WarmModelSquareOrder()

	// The addresses from which users call the API, added up in memory
	model.StartUserIpSaving()
	model.StartRequestDetailCleanup()

	// CHANNEL_UPDATE_FREQUENCY schedules the update of all balances, a system
	// task registered below.
	if os.Getenv("CHANNEL_UPDATE_FREQUENCY") != "" {
		if _, err := strconv.Atoi(os.Getenv("CHANNEL_UPDATE_FREQUENCY")); err != nil {
			common.FatalLog(common.LogText("failed to parse CHANNEL_UPDATE_FREQUENCY: %s", err.Error()))
		}
	}

	// Codex credential auto-refresh check every 10 minutes, refresh when expires within 1 day
	service.StartCodexCredentialAutoRefreshTask()

	// Plugin credential refresh before expiry, on the master node every minute
	service.StartPluginCredentialRefreshTask()

	// Subscription quota reset task (daily/weekly/monthly/custom)
	service.StartSubscriptionQuotaResetTask()

	// Expiring check-in / invite rewards and pending invite rewards
	service.StartBonusExpiryTask()

	// Invite abuse rule: disables inviters whose invited users never recharge
	service.StartInviteAbuseBanTask()

	// Report this process as a system instance so the System Info page can show
	// all currently alive nodes in multi-instance deployments.
	service.StartSystemInstanceReporter()

	// Wire task polling adaptor factory (breaks service -> relay import cycle).
	// Must run before the system task runner starts: the async_task_poll handler
	// calls service.RunTaskPollingOnce, which needs this factory set.
	service.GetTaskAdaptorFunc = func(platform constant.TaskPlatform) service.TaskPollingAdaptor {
		a := relay.GetTaskAdaptor(platform)
		if a == nil {
			return nil
		}
		return a
	}
	service.ReportTaskFunc = requestplugin.ReportTask

	// Register the periodic channel test, balance update, upstream model update,
	// and async task polling (Midjourney / Suno / video) jobs as scheduled system tasks
	// (DB-lease dedup across masters + run history), then start the runner that
	// schedules and executes them. Master-only execution and the UpdateTask
	// switch are enforced inside the runner and each handler's Enabled().
	controller.RegisterScheduledSystemTasks()
	service.StartSystemTaskRunner()

	if common.BatchUpdateEnabled {
		common.SysLog(common.LogText("batch update enabled with interval %ss", strconv.Itoa(common.BatchUpdateInterval)))
		model.InitBatchUpdater()
	}

	host := os.Getenv("HOST")
	if os.Getenv("ENABLE_PPROF") == "true" {
		gopool.Go(func() {
			log.Println(http.ListenAndServe(net.JoinHostPort(host, "8005"), nil))
		})
		go common.Monitor()
		common.SysLog(common.LogText("pprof enabled"))
	}

	err = common.StartPyroScope()
	if err != nil {
		common.SysError(common.LogText("start pyroscope error : %v", err))
	}

	// Initialize HTTP server
	server := gin.New()
	if err := middleware.ConfigureTrustedProxies(server); err != nil {
		common.FatalLog(common.LogText("failed to configure trusted proxies: %s", err.Error()))
		return
	}
	server.Use(middleware.PanicRecover())
	// This will cause SSE not to work!!!
	//server.Use(gzip.Gzip(gzip.DefaultCompression))
	server.Use(middleware.RequestId())
	server.Use(middleware.Version())
	server.Use(middleware.I18n())
	middleware.SetUpLogger(server)
	// 重置密码页的地址里有重置令牌，统计脚本会把完整地址（含查询参数）发给统计服务，
	// 所以这些页面用不含统计脚本的首页（保留占位注释）
	privateIndexPage := bytes.ReplaceAll(indexPage, []byte("<!--umami-->\n"), []byte("<!--Umami QuantumNous-->\n"))
	privateIndexPage = bytes.ReplaceAll(privateIndexPage, []byte("<!--Google Analytics-->\n"), []byte("<!--Google Analytics QuantumNous-->\n"))
	InjectUmamiAnalytics()
	InjectGoogleAnalytics()

	// 设置路由
	router.SetRouter(server, router.WebAssets{
		BuildFS:          buildFS,
		IndexPage:        indexPage,
		PrivateIndexPage: privateIndexPage,
	})
	var port = os.Getenv("PORT")
	if port == "" {
		port = strconv.Itoa(*common.Port)
	}

	handlers := &httpAccountingDrain{handler: server}
	srv := &http.Server{
		Addr:    net.JoinHostPort(host, port),
		Handler: handlers,
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return service.KeepClientConn(context.WithValue(ctx, httpConnectionContextKey{}, conn), conn)
		},
	}
	// Requests waiting for a NovelAI key are answered at once and never sent,
	// while the generations already running finish.
	srv.RegisterOnShutdown(novelai.StopGenerationQueues)

	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			common.FatalLog(common.LogText("failed to start HTTP server: %s", err.Error()))
		}
	}()

	time.Sleep(100 * time.Millisecond)

	common.LogStartupSuccess(startTime, host, port)

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	sig := <-quit
	common.SysLog(common.LogText("received signal: %v, shutting down...", sig))

	// 内存里攒着的用量（用户、令牌、渠道的额度，看板数据，用户的调用 IP）马上写一次，等请求结束时
	// 每 2 秒再写，最后再写一次：容器被强制结束时，最多丢最后几秒的，而不是全部
	finishSaving := model.SaveUsageDuringShutdown()
	// The background tasks end now and give back their leases, so that another
	// node, or this one after its restart, goes on with them at once.
	go service.StopSystemTaskRunner(context.Background())
	shutdown := accountingShutdown{
		drainHandlers: handlers.Drain,
		stopTasks:     service.StopSystemTaskRunner,
		waitEmails:    controller.WaitForAccountEmails,
		waitRefunds: func(ctx context.Context) error {
			deadline, _ := ctx.Deadline()
			return service.WaitForBilling(time.Until(deadline))
		},
		flush: func(ctx context.Context) error {
			common.SysLog(common.LogText("flushing batched quota updates before exit"))
			deadline, _ := ctx.Deadline()
			return common.WaitForShutdown(ctx, finishSaving(time.Until(deadline)))
		},
	}

	// SSE streams may run for minutes; give them time to finish before forced exit
	shutdownTimeout := time.Duration(common.GetEnvOrDefault("SHUTDOWN_TIMEOUT_SECONDS", 120)) * time.Second
	service.DrainServer(srv, shutdownTimeout)
	// What was cut off settles, and failed requests get their charge back. That
	// takes 15 seconds at most, and the last save has 10 more: the container is
	// given 30 more than SHUTDOWN_TIMEOUT_SECONDS (deploy/docker-compose.yml).
	err = shutdownAccounting(shutdown, 9*time.Second, 6*time.Second, 10*time.Second)
	// Within the 5 seconds that are left of those 30
	service.WaitForRequestDetails(3 * time.Second)
	if err != nil {
		common.SysError(common.LogText("server exited with incomplete accounting drain: %v", err))
	} else {
		common.SysLog(common.LogText("server exited"))
	}
}

type httpConnectionContextKey struct{}

// Server.Close can return before disconnected handlers finish settlement.
// Only upgraded connections need to be closed here.
type httpAccountingDrain struct {
	handler  http.Handler
	mu       sync.RWMutex
	active   sync.WaitGroup
	upgraded sync.Map
	done     chan struct{}
}

func (d *httpAccountingDrain) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Stop admission before Wait, even on the forced-close path.
	d.mu.RLock()
	if d.done != nil {
		d.mu.RUnlock()
		http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
		return
	}
	d.active.Add(1)
	defer d.active.Done()
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		if conn, ok := r.Context().Value(httpConnectionContextKey{}).(net.Conn); ok {
			d.upgraded.Store(conn, struct{}{})
			defer d.upgraded.Delete(conn)
		}
	}
	d.mu.RUnlock()
	d.handler.ServeHTTP(w, r)
}

func (d *httpAccountingDrain) Drain(ctx context.Context) error {
	d.mu.Lock()
	if d.done == nil {
		d.done = make(chan struct{})
		go func() {
			d.upgraded.Range(func(key, _ any) bool {
				_ = key.(net.Conn).Close()
				return true
			})
			d.active.Wait()
			close(d.done)
		}()
	}
	done := d.done
	d.mu.Unlock()
	return common.WaitForShutdown(ctx, done)
}

type accountingShutdown struct {
	drainHandlers, stopTasks func(context.Context) error
	waitEmails, waitRefunds  func(context.Context) error
	flush                    func(context.Context) error
}

// A stuck WebSocket must not delay cancellation of the task runner or consume
// the deadline for already submitted work. Always reserve a fresh SQL window.
// What a stage does not use of its time is left to the ones after it.
func shutdownAccounting(s accountingShutdown, producerTimeout, workerTimeout, persistTimeout time.Duration) error {
	deadline := time.Now().Add(producerTimeout)
	producers, cancelProducers := context.WithDeadline(context.Background(), deadline)
	var wg sync.WaitGroup
	var tasksErr, emailsErr, refundsErr, flushErr error
	wg.Go(func() { tasksErr = s.stopTasks(producers) })
	handlersErr := s.drainHandlers(producers)
	wg.Wait()
	cancelProducers()

	deadline = deadline.Add(workerTimeout)
	workers, cancelWorkers := context.WithDeadline(context.Background(), deadline)
	wg.Go(func() { emailsErr = s.waitEmails(workers) })
	wg.Go(func() { refundsErr = s.waitRefunds(workers) })
	wg.Wait()
	cancelWorkers()

	if s.flush != nil {
		persist, cancel := context.WithDeadline(context.Background(), deadline.Add(persistTimeout))
		flushErr = s.flush(persist)
		cancel()
	}

	var errs []error
	for _, stage := range []struct {
		name string
		err  error
	}{
		{"HTTP handlers", handlersErr}, {"system tasks", tasksErr},
		{"account emails", emailsErr}, {"billing refunds", refundsErr},
		{"batch flush", flushErr},
	} {
		if stage.err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", stage.name, stage.err))
		}
	}
	return errors.Join(errs...)
}

func InjectUmamiAnalytics() {
	analyticsInjectBuilder := &strings.Builder{}
	if os.Getenv("UMAMI_WEBSITE_ID") != "" {
		umamiSiteID := os.Getenv("UMAMI_WEBSITE_ID")
		umamiScriptURL := os.Getenv("UMAMI_SCRIPT_URL")
		if umamiScriptURL == "" {
			umamiScriptURL = "https://analytics.umami.is/script.js"
		}
		// async, not defer: a deferred tag here runs before the app's own deferred
		// scripts, so a slow or unreachable analytics host would hold up the page.
		analyticsInjectBuilder.WriteString("<script async src=\"")
		analyticsInjectBuilder.WriteString(umamiScriptURL)
		analyticsInjectBuilder.WriteString("\" data-website-id=\"")
		analyticsInjectBuilder.WriteString(umamiSiteID)
		analyticsInjectBuilder.WriteString("\"></script>")
	}
	analyticsInjectBuilder.WriteString("<!--Umami QuantumNous-->\n")
	analyticsInject := []byte(analyticsInjectBuilder.String())
	placeholder := []byte("<!--umami-->\n")
	indexPage = bytes.ReplaceAll(indexPage, placeholder, analyticsInject)
}

func InjectGoogleAnalytics() {
	analyticsInjectBuilder := &strings.Builder{}
	if os.Getenv("GOOGLE_ANALYTICS_ID") != "" {
		gaID := os.Getenv("GOOGLE_ANALYTICS_ID")
		// Google Analytics 4 (gtag.js)
		analyticsInjectBuilder.WriteString("<script async src=\"https://www.googletagmanager.com/gtag/js?id=")
		analyticsInjectBuilder.WriteString(gaID)
		analyticsInjectBuilder.WriteString("\"></script>")
		analyticsInjectBuilder.WriteString("<script>")
		analyticsInjectBuilder.WriteString("window.dataLayer = window.dataLayer || [];")
		analyticsInjectBuilder.WriteString("function gtag(){dataLayer.push(arguments);}")
		analyticsInjectBuilder.WriteString("gtag('js', new Date());")
		analyticsInjectBuilder.WriteString("gtag('config', '")
		analyticsInjectBuilder.WriteString(gaID)
		analyticsInjectBuilder.WriteString("');")
		analyticsInjectBuilder.WriteString("</script>")
	}
	analyticsInjectBuilder.WriteString("<!--Google Analytics QuantumNous-->\n")
	analyticsInject := []byte(analyticsInjectBuilder.String())
	placeholder := []byte("<!--Google Analytics-->\n")
	indexPage = bytes.ReplaceAll(indexPage, placeholder, analyticsInject)
}

func InitResources() error {
	// Initialize resources here if needed
	// This is a placeholder function for future resource initialization
	err := godotenv.Load(".env")
	if err != nil {
		if common.DebugEnabled {
			common.SysLog(common.LogText("No .env file found, using default environment variables. If needed, please create a .env file and set the relevant variables."))
		}
	}

	// 加载环境变量
	common.InitEnv()

	logger.SetupLogger()

	// Report legacy names only. Never log values or copy a node's environment
	// into the settings shared by the cluster.
	for _, legacy := range []struct{ env, option string }{
		{"CHANNEL_TEST_FREQUENCY", "monitor_setting.auto_test_channel_minutes"},
		{"CHANNEL_TEST_ENABLED", "monitor_setting.auto_test_channel_enabled"},
		{"SMTP_STARTTLS_ENABLE", "SMTPStartTLSEnabled"},
		{"SMTP_STARTTLS_ENABLED", "SMTPStartTLSEnabled"},
		{"SMTP_INSECURE_SKIP_VERIFY", "SMTPInsecureSkipVerify"},
		{"SMTP_TLS_INSECURE_SKIP_VERIFY", "SMTPInsecureSkipVerify"},
		{"TASK_PLUGIN_ENABLED", "TaskPluginEnabled"},
		{"GEMINI_SAFETY_SETTING", "gemini.safety_settings"},
	} {
		if os.Getenv(legacy.env) != "" {
			logger.LogWarn(context.Background(), common.LogText("Environment variable %s is deprecated. Configure %s in the admin console.", legacy.env, legacy.option))
		}
	}

	// Initialize model settings
	ratio_setting.InitRatioSettings()

	service.InitHttpClient()

	// Initialize SQL Database
	err = model.InitDB()
	if err != nil {
		common.FatalLog(common.LogText("failed to initialize database: %s", err.Error()))
		return err
	}
	// Before the loads below: a write made while they run is reloaded later.
	service.ReadStartupSyncRevisions()
	if err = authz.Init(model.DB); err != nil {
		common.FatalLog(common.LogText("failed to initialize authorization: %s", err.Error()))
		return err
	}
	if authz.BuiltInRolesChanged() {
		model.BumpSyncTopic(model.SyncTopicAuthz)
	}
	if common.PasswordLoginEncryptionEnabled {
		if err = model.InitPasswordEncryption(); err != nil {
			common.FatalLog(common.LogText("failed to initialize password encryption: %s", err.Error()))
			return err
		}
	}

	model.CheckSetup()

	// Initialize options, should after model.InitDB()
	if common.IsMasterNode {
		if err := model.MigrateRetiredFrontendOptions(); err != nil {
			common.SysError(common.LogText("failed to migrate retired frontend options: %s", err.Error()))
		}
		if err := model.MigrateSensitiveWords(); err != nil {
			common.SysError(common.LogText("failed to migrate sensitive words: %s", err.Error()))
		}
	}
	model.InitOptionMap()

	// Decide the login signing key (common.SessionSecret, and CryptoSecret
	// unless CRYPTO_SECRET is set) before Redis, the routes and the background
	// tasks: they all sign or cache with it, and nothing above reads it.
	model.InitSessionSecret()

	// 清理旧的磁盘缓存文件
	common.CleanupOldCacheFiles()

	// Initialize SQL Database
	err = model.InitLogDB()
	if err != nil {
		return err
	}

	// Initialize Redis
	err = common.InitRedisClient()
	if err != nil {
		return err
	}

	perfmetrics.Init()

	// 启动系统监控
	common.StartSystemMonitor()

	// Initialize i18n
	err = i18n.Init()
	if err != nil {
		common.SysError(common.LogText("failed to initialize i18n: %s", err.Error()))
		// Don't return error, i18n is not critical
	} else {
		common.SysLog(common.LogText("i18n initialized with languages: %s", strings.Join(i18n.SupportedLanguages(), ", ")))
	}
	// Register user language loader for lazy loading
	i18n.SetUserLangLoader(model.GetUserLanguage)

	// Load custom OAuth providers from database
	err = oauth.LoadCustomProviders()
	if err != nil {
		common.SysError(common.LogText("failed to load custom OAuth providers: %s", err.Error()))
		// Don't return error, custom OAuth is not critical
		// The node sync loads them again on its first tick.
		service.SyncTopicLoadFailed(model.SyncTopicOAuthProviders, err)
	}

	service.StartAuthArtifactCleanup()

	return nil
}
