// main.go
package main

import (
	"context"
	"errors"
	"fmt"
	"go-backend/common"
	"go-backend/controller"
	"go-backend/middleware"
	"go-backend/model"
	"go-backend/plugin"
	"go-backend/router"
	"go-backend/service"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/gin-contrib/sessions"
	"github.com/gin-contrib/sessions/cookie"
	"github.com/gin-gonic/gin"
	"github.com/joho/godotenv"
	_ "go-backend/plugins"
)

var logger *common.SysLogger

func main() {
	// .env config load
	err := godotenv.Load(".env")
	if err != nil {
		fmt.Println(err)
	}
	autoUpdate, _ := strconv.ParseBool(os.Getenv("AUTO_UPDATE"))
	if autoUpdate && os.Getenv(service.UpdateChildEnv) != "1" {
		os.Exit(service.RunUpdateLauncher())
	}
	os.Exit(runBackend())
}

func runBackend() (exitCode int) {
	common.LoadEnv()

	// Setup logger
	common.SetupLogger()
	err := common.IntiLogger("system")
	if err != nil {
		fmt.Println(err)
		return
	}

	logger = common.Logger
	logger.Infof("Backend Server Engine | %s%s started", common.Version, common.ColorBuild)

	if os.Getenv("DEBUG") != "true" {
		logger.Info(common.ColorGreen + "Running in Release Mode" + common.ColorReset)
		gin.SetMode(gin.ReleaseMode)
	} else {
		logger.Info(common.ColorBrightCyan + "Debug mode is enabled, running in Debug Mode" + common.ColorReset)
	}

	// 初始化棄用 token 表
	common.InitTokenRegister()

	err = controller.InitLogger()
	if err != nil {
		fmt.Println(err)
		return
	}

	// init DB
	err = model.InitDB()
	if err != nil {
		logger.Fatal("failed to init DB: %s", err.Error())
	}
	errUpLog := model.InitUpdateLogTable()
	if errUpLog != nil {
		logger.Fatal("failed to init update log table: %s", errUpLog.Error())
	}

	// check root user
	err = model.CheckRootUser()
	if err != nil {
		logger.Errorf("failed to create root user: %s", err.Error())
	}

	// init HTTP server
	server := gin.New()
	// Only trust X-Forwarded-For from TRUSTED_PROXIES; empty means use the TCP peer address.
	if err := server.SetTrustedProxies(common.EnvList("TRUSTED_PROXIES")); err != nil {
		logger.Fatal("invalid TRUSTED_PROXIES: %s", err.Error())
	}
	server.Use(gin.CustomRecovery(func(c *gin.Context, err any) {
		logger.Errorf("panic detected: %v", err)
		err = common.SendErrorToDc(fmt.Sprintf("Panic detected: %v", err))
		if err != nil {
			logger.Errorf("Failed to send error to Discord: %v", err)
		}
		c.JSON(http.StatusInternalServerError, gin.H{
			"error": gin.H{
				"message": fmt.Sprintf("Unknown Error: %v", err),
				"type":    "unknown_panic",
			},
		})
	}))

	server.Use(common.TxGuard())
	server.Use(middleware.RequestId())
	middleware.SetUpLogger(server)

	// init session store
	store := cookie.NewStore([]byte(common.SessionSecret))
	store.Options(sessions.Options{
		Path:     "/",
		MaxAge:   2592000, // 30 days
		HttpOnly: true,
		Secure:   os.Getenv("SESSION_COOKIE_SECURE") == "true",
		SameSite: http.SameSiteStrictMode,
	})
	server.Use(sessions.Sessions("session", store))

	// set router
	// init manager session
	pl := common.GetPortList(30000, 30050)
	mgr := service.NewServerManager(pl)
	svc := service.NewServerService(mgr)
	c := controller.NewServerController(svc)
	router.SetRouter(server, c)

	sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSig()
	updateCtx, cancelUpdates := context.WithCancel(sigCtx)
	defer cancelUpdates()

	// unified manual shutdown trigger for non-signal paths.
	manualCtx, manualCancel := context.WithCancel(context.Background())
	defer manualCancel()
	var shutdownOnce sync.Once
	triggerShutdown := func(reason string, code int) {
		shutdownOnce.Do(func() {
			exitCode = code
			cancelUpdates()
			common.RollbackOpenTxs()
			if err := service.ShutdownModpackSessions(); err != nil {
				logger.Errorf("Save modpack sessions: %v", err)
			}
			var errCleanup *common.ErrCleanUpStack
			errCleanup = mgr.CleanUpHook()
			if errCleanup != nil {
				errs := errCleanup.Unwrap()
				for i := range errs {
					logger.Errorf("Cleanup error: %s", errs[i].Error())
				}
			}
			logger.Infof("Shutdown requested: %s", reason)
			manualCancel()
		})
	}

	busy := func() bool { return mgr.HasRunningServers() || service.HasActiveInstalls() }
	onUpdate := func() { triggerShutdown("auto-update", service.UpdateExitCode) }
	if err := service.CheckForUpdates(updateCtx, busy); err == nil {
		onUpdate()
		return
	} else if !errors.Is(err, service.ErrAlreadyLatest) && !errors.Is(err, service.ErrUpdateDisabled) {
		logger.Errorf("Update check failed: %s", err.Error())
	}
	if sigCtx.Err() != nil {
		triggerShutdown("signal", 0)
		return
	}

	// 背景事件 初始化
	common.InitEventLoop()
	common.EL.Start()
	if err := common.EL.RegisterEvent("Clear-Tokens", common.RevokedTokens.ClearEvent, 7*time.Hour, -1); err != nil {
		logger.Fatal("failed to register Clear-Tokens event: " + err.Error())
		return
	}
	if err := eventRegister(service.BuildUpdateChecker(updateCtx, busy, onUpdate)); err != nil {
		logger.Fatal("failed to register events: " + err.Error())
		return
	}

	time.Sleep(500 * time.Millisecond)

	// get port and start server
	var port = os.Getenv("PORT")
	if port == "" {
		port = strconv.Itoa(*common.Port)
	}

	// finally init PluginInitialize
	err = plugin.PluginInitialize(server)
	if err != nil {
		logger.Fatal("failed to initialize plugin: " + err.Error())
	}

	logger.Infof("HTTP server listening on :%s, Ctrl+C To close.", port)

	httpServer := &http.Server{
		Addr:    ":" + port,
		Handler: server,
	}

	serverErrCh := make(chan error, 1)
	go func() {
		err := httpServer.ListenAndServe()
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErrCh <- err
			return
		}
		serverErrCh <- nil
	}()

	select {
	case <-sigCtx.Done():
		triggerShutdown("signal", 0)
	case <-manualCtx.Done():
		// triggered by non-signal shutdown sources.
	case err := <-serverErrCh:
		if err != nil {
			logger.Errorf("failed to start HTTP server: %s", err.Error())
		}
		triggerShutdown("HTTP server stopped", 0)
	}

	common.EL.StopEventLoop()

	// Shutdown HTTP server and wait
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Errorf("HTTP server shutdown error: %s", err.Error())
	}
	return
}

func eventRegister(upf func() error) error {
	if err := common.EL.RegisterEvent("Modpack-Session-Cleanup", service.PruneModpackSessions, time.Minute, -1); err != nil {
		return err
	}
	if err := common.EL.RegisterEvent("Auto-Update", upf, 24*3*time.Hour, -1); err != nil {
		logger.Errorf("failed to register update checker: %s", err.Error())
	}

	if err := common.EL.RegisterEvent("Mod-Version-AutoSync", service.SyncInstalledModVersions, 24*time.Hour, -1); err != nil {
		logger.Errorf("failed to register mod version auto-sync: %s", err.Error())
	}

	return nil
}
