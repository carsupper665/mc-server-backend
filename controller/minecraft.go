package controller

import (
	"encoding/json"
	"errors"
	"fmt"
	"go-backend/common"
	"go-backend/model"
	"go-backend/service"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

var createMinecraftServer = service.StartCreateServer

// CreateServer validates the request, records the server as installing and returns 202.
// Installation runs in the background; progress uses the modpack install session APIs
// (/server/mod/job/:ins_ses_id and /server/mod/subscribe/:ins_ses_id).
func CreateServer(c *gin.Context) {
	var req service.CreateServerRequest

	if err := c.ShouldBindJSON(&req); err != nil {
		common.LogDebug(c.Request.Context(), "CreateMinecraftServer request binding error: "+err.Error())
		c.JSON(400, gin.H{"error": "Invalid request"})
		return
	}

	_, _, uid_uint, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	// The reservation covers validation until the installing record is in the database.
	release, status, body := reserveServerCreation(uid_uint)
	if status != 0 {
		c.JSON(status, body)
		return
	}

	defer release()

	xms, xmx, status, body := defaultMemoryForUser(uid_uint)
	if status != 0 {
		c.JSON(status, body)
		return
	}

	session, err := createMinecraftServer(c.Request.Context(), uid_uint, req, xms, xmx)
	if err != nil {
		if status, body, ok := versionErrorResponse(err); ok {
			c.JSON(status, body)
			return
		}
		common.LogError(c.Request.Context(), "CreateMinecraftServer error: "+err.Error())
		c.JSON(500, gin.H{"error": "Failed to create server"})
		return
	}

	c.JSON(http.StatusAccepted, gin.H{"server_id": session.ServerID, "ins_ses_id": session.SessionID})
}

func versionErrorResponse(err error) (int, gin.H, bool) {
	switch {
	case errors.Is(err, service.ErrUnsupportedServerType):
		return http.StatusBadRequest, gin.H{"error": "unsupported server type", "code": "UNSUPPORTED_SERVER_TYPE"}, true
	case errors.Is(err, service.ErrUnsupportedVersion):
		return http.StatusBadRequest, gin.H{"error": "unsupported version", "code": "UNSUPPORTED_VERSION"}, true
	}
	return 0, nil, false
}

// GetAllVanillaVersions is the /vinfo alias of GET /public/versions/vanilla.
func GetAllVanillaVersions(c *gin.Context) {
	versions, err := service.ListVanillaVersions(c.Request.Context(), c.Query("type"))
	if err != nil || len(versions) == 0 {
		if err != nil {
			common.LogError(c.Request.Context(), "GetAllVanillaVersions error: "+err.Error())
		}
		c.JSON(503, gin.H{"error": "version list unavailable", "code": "VERSION_SOURCE_UNAVAILABLE"})
		return
	}
	c.JSON(200, gin.H{"versions": versions})
}

// GetVersions: GET /public/versions/:loader (vanilla, fabric, forge, neoforge).
// Without ?mc it lists supported MC versions ([{id,type,stable}]); vanilla accepts
// ?type=release|snapshot|all. With ?mc it lists loader versions
// ([{id,mc_version,stable,latest,recommended}], newest first).
func GetVersions(c *gin.Context) {
	loader := strings.ToLower(c.Param("loader"))
	mc := strings.TrimSpace(c.Query("mc"))
	var (
		versions any
		err      error
	)
	if mc == "" || loader == service.Vanilla {
		versions, err = service.ListGameVersions(c.Request.Context(), loader, c.Query("type"))
	} else {
		versions, err = service.ListLoaderBuilds(c.Request.Context(), loader, mc)
	}
	if err != nil {
		if errors.Is(err, service.ErrUnsupportedServerType) {
			c.JSON(404, gin.H{"error": "unsupported server type", "code": "UNSUPPORTED_SERVER_TYPE"})
			return
		}
		common.LogError(c.Request.Context(), "GetVersions error: "+err.Error())
		c.JSON(503, gin.H{"error": "version list unavailable", "code": "VERSION_SOURCE_UNAVAILABLE"})
		return
	}
	if mc != "" && loader != service.Vanilla {
		c.JSON(200, gin.H{"mc_version": mc, "versions": versions})
		return
	}
	c.JSON(200, gin.H{"versions": versions})
}

func GetAllFabricVersions(c *gin.Context) {
	versions, err := service.GetAllFabricVersions()
	if len(versions) == 0 || err != nil {
		common.LogError(c.Request.Context(), "GetAllFabricVersions error: "+err.Error())
		c.JSON(404, gin.H{"error": ""})
		return
	}
	c.JSON(200, gin.H{"versions": versions})
}

func MyServers(c *gin.Context) {
	_, _, uid, err := getPayloadAndId(c)

	servers, err := model.GetUserServers(uid)
	if err != nil {
		common.LogDebug(c.Request.Context(), "GetUserServers error: "+err.Error())
		c.JSON(500, gin.H{"error": "Failed to retrieve servers"})
		return
	}

	c.JSON(200, servers)
}

func ServerDetails(c *gin.Context) {
	sid := c.Param("server_id")
	if sid == "" {
		c.JSON(404, gin.H{"error": "Server not found"})
		return
	}
	_, _, uid, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": ""})
		return
	}
	if err := model.IsOwner(uid, sid); err != nil {
		serverLookupError(c, err)
		return
	}

	server, err := model.GetServerByID(uid, sid)
	if err != nil {
		c.JSON(500, gin.H{"error": "Failed to retrieve server"})
		return
	}
	c.JSON(200, gin.H{"server": server})
}

// Hide whether a server exists when it does not belong to the caller.
func serverLookupError(c *gin.Context, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "Server not found"})
		return
	}
	c.JSON(http.StatusInternalServerError, gin.H{"error": "Internal server error"})
}

func EditServerMemory(c *gin.Context) {
	sid := c.Param("server_id")
	if sid == "" {
		c.JSON(400, gin.H{"error": "Server ID is required"})
		return
	}

	_, _, uid, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	var req struct {
		Xmx string  `json:"xmx" binding:"required"`
		Xms *string `json:"xms"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "請求格式錯誤"})
		return
	}

	xmx, err := parseMemBytes(req.Xmx)
	if err != nil || xmx <= 0 {
		c.JSON(400, gin.H{"error": "Xmx 格式無效"})
		return
	}

	var xmsPtr *int64
	if req.Xms != nil {
		parsed, err := parseMemBytes(*req.Xms)
		if err != nil {
			c.JSON(400, gin.H{"error": "Xms 格式無效"})
			return
		}
		xmsPtr = &parsed
	}

	server, err := model.GetServerByID(uid, sid)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(404, gin.H{"error": "Server not found"})
			return
		}
		c.JSON(500, gin.H{"error": "Internal server error"})
		return
	}

	effectiveXms := server.Xms
	if xmsPtr != nil {
		effectiveXms = *xmsPtr
	}
	if effectiveXms > xmx {
		c.JSON(400, gin.H{"error": "Xms 不能大於 Xmx"})
		return
	}

	if status, body, blocked := memoryLimitResponse(uid, xmx); blocked {
		c.JSON(status, body)
		return
	}

	if err := model.EditServerMemory(uid, sid, xmx, xmsPtr); err != nil {
		c.JSON(500, gin.H{"error": "無法更新記憶體設定"})
		return
	}

	c.JSON(200, gin.H{"message": "記憶體設定已更新，下次啟動生效"})
}

func EditServerArgs(c *gin.Context) {
	sid := c.Param("server_id")
	if sid == "" {
		c.JSON(400, gin.H{"error": "Server ID is required"})
		return
	}

	_, _, uid, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	var req struct {
		Args string `json:"args"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "請求格式錯誤"})
		return
	}

	if utf8.RuneCountInString(req.Args) > 1000 {
		c.JSON(400, gin.H{"error": "JVM 參數不能超過 1000 字"})
		return
	}

	_, isRoot, status, body := userPermission(uid)
	if status != 0 {
		c.JSON(status, body)
		return
	}
	if !isRoot {
		c.JSON(http.StatusForbidden, gin.H{"error": "只有 Root 可以修改 JVM 參數", "code": "PERM_EDIT_ARGS"})
		return
	}

	if err := model.EditServerArgs(uid, sid, req.Args); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(404, gin.H{"error": "Server not found"})
			return
		}
		c.JSON(500, gin.H{"error": "無法更新 JVM 參數"})
		return
	}

	c.JSON(200, gin.H{"message": "JVM 參數已更新，下次啟動生效"})
}

func getPayloadAndId(c *gin.Context) (map[string]any, string, uint, error) {
	payload := c.MustGet("payload").(map[string]any)
	rawUID := c.MustGet("stringId").(string)
	uid := c.MustGet("uintId").(uint)

	return payload, rawUID, uid, nil
}

func userPermission(uid uint) (perm common.Permission, isRoot bool, status int, body gin.H) {
	role, err := model.GetRole(uid)
	if err != nil {
		return common.Permission{}, false, http.StatusInternalServerError, gin.H{"error": "Internal server error"}
	}
	if common.IsRoot(role) {
		return common.Permission{}, true, 0, nil
	}
	perm, ok := common.PermFor(role)
	if !ok {
		return common.Permission{}, false, http.StatusForbidden, gin.H{"error": "角色未定義", "code": "PERM_ROLE_UNDEFINED"}
	}
	return perm, false, 0, nil
}

// serverCreationMu protects the count check and per-user reservations. Never hold
// it during downloads. Import uses it only for its final check and initial DB insert.
var serverCreationMu sync.Mutex
var pendingServerCreations = make(map[uint]int64)

func reserveServerCreation(uid uint) (release func(), status int, body gin.H) {
	serverCreationMu.Lock()
	defer serverCreationMu.Unlock()
	if status, body, blocked := createServerLimitResponseLocked(uid); blocked {
		return nil, status, body
	}
	role, err := model.GetRole(uid)
	if err != nil {
		return nil, http.StatusInternalServerError, gin.H{"error": "Internal server error"}
	}
	if common.IsRoot(role) {
		return func() {}, 0, nil
	}
	pendingServerCreations[uid]++
	return func() {
		serverCreationMu.Lock()
		defer serverCreationMu.Unlock()
		pendingServerCreations[uid]--
		if pendingServerCreations[uid] == 0 {
			delete(pendingServerCreations, uid)
		}
	}, 0, nil
}

func createServerLimitResponse(uid uint) (status int, body gin.H, blocked bool) {
	serverCreationMu.Lock()
	defer serverCreationMu.Unlock()
	return createServerLimitResponseLocked(uid)
}

// Caller must hold serverCreationMu.
func createServerLimitResponseLocked(uid uint) (status int, body gin.H, blocked bool) {
	perm, isRoot, status, body := userPermission(uid)
	if status != 0 {
		return status, body, true
	}
	if isRoot {
		return 0, nil, false
	}
	if !perm.CanCreateServer {
		return http.StatusForbidden, gin.H{"error": "沒有建立伺服器的權限"}, true
	}
	count, err := model.GetServerCount(uid)
	if err != nil {
		return http.StatusInternalServerError, gin.H{"error": "Internal server error"}, true
	}
	if count+pendingServerCreations[uid] >= perm.MaxServerCount {
		return http.StatusForbidden, gin.H{
			"error": "已達伺服器數量上限",
			"code":  "PERM_SERVER_LIMIT",
		}, true
	}
	return 0, nil, false
}

func onlineLimitResponse(uid uint, onlineCount int) (status int, body gin.H, blocked bool) {
	perm, isRoot, status, body := userPermission(uid)
	if status != 0 {
		return status, body, true
	}
	if isRoot {
		return 0, nil, false
	}
	if int64(onlineCount) >= perm.MaxOnlineCount {
		return http.StatusForbidden, gin.H{
			"error": "已達同時運行上限",
			"code":  "PERM_ONLINE_LIMIT",
		}, true
	}
	return 0, nil, false
}

func defaultMemoryForUser(uid uint) (xms, xmx int64, status int, body gin.H) {
	perm, isRoot, status, body := userPermission(uid)
	if status != 0 {
		return 0, 0, status, body
	}
	xms, xmx = common.DefaultServerMemory(perm.ServerMaxMem, isRoot)
	return xms, xmx, 0, nil
}

func memoryLimitResponse(uid uint, xmx int64) (status int, body gin.H, blocked bool) {
	perm, isRoot, status, body := userPermission(uid)
	if status != 0 {
		return status, body, true
	}
	if isRoot {
		return 0, nil, false
	}
	if xmx > perm.ServerMaxMem {
		return http.StatusForbidden, gin.H{
			"error": "記憶體設定超過上限，請調小記憶體",
			"code":  "PERM_MEMORY_LIMIT",
		}, true
	}
	return 0, nil, false
}

func modLimitResponse(uid uint, serverID string) (status int, body gin.H, blocked bool) {
	perm, isRoot, status, body := userPermission(uid)
	if status != 0 {
		return status, body, true
	}
	if isRoot {
		return 0, nil, false
	}
	count, err := model.GetModCount(serverID)
	if err != nil {
		return http.StatusInternalServerError, gin.H{"error": "Internal server error"}, true
	}
	// Async installs return before server_mods is written.
	count += int64(service.CountPendingInstallJobs(serverID))
	if count >= perm.MaxModsCount {
		return http.StatusForbidden, gin.H{
			"error": "已達 mod 數量上限",
			"code":  "PERM_MOD_LIMIT",
		}, true
	}
	return 0, nil, false
}

func modpackModLimitResponse(uid uint, modCount int) (status int, body gin.H, blocked bool) {
	perm, isRoot, status, body := userPermission(uid)
	if status != 0 {
		return status, body, true
	}
	if isRoot {
		return 0, nil, false
	}
	if int64(modCount) > perm.MaxModsCount {
		return http.StatusForbidden, gin.H{
			"error":     fmt.Sprintf("整合包有 %d 個 mod，超過上限 %d 個", modCount, perm.MaxModsCount),
			"code":      "PERM_MOD_LIMIT",
			"mod_count": modCount,
			"max_mods":  perm.MaxModsCount,
		}, true
	}
	return 0, nil, false
}

func isInstalling(status string) bool {
	return status == string(service.JobQueued) || status == string(service.JobRunning)
}

// installStateResponse blocks starting a server whose installation is unfinished or failed.
func installStateResponse(status string) (int, gin.H, bool) {
	switch {
	case status == "" || status == string(service.JobCompleted):
		return 0, nil, false
	case isInstalling(status):
		return http.StatusConflict, gin.H{"error": "server installation is not complete", "code": "SERVER_INSTALLING"}, true
	}
	return http.StatusConflict, gin.H{"error": "server installation failed", "code": "INSTALL_FAILED"}, true
}

func startFailureResponse(err error) (status int, body gin.H) {
	switch {
	case errors.Is(err, service.ErrAlreadyRunning):
		return http.StatusConflict, gin.H{"error": err.Error()}
	case errors.Is(err, service.ErrNotFound):
		return http.StatusNotFound, gin.H{"error": err.Error()}
	default:
		return http.StatusInternalServerError, gin.H{"error": "Failed to start server"}
	}
}

// --------------------Server Controller--------------------

type ServerController struct {
	svc *service.ServerService
}

type SaveRollBackRequest struct {
	FileName string `json:"file_name"`
	ServerID string `json:"server_id" binding:"required"`
}

func (sc *ServerController) ListServerBackup(c *gin.Context) {
	serverID := c.Param("server_id")
	if serverID == "" {
		c.JSON(400, gin.H{"error": "Server ID is required"})
		return
	}

	_, _, uintID, err := getPayloadAndId(c)

	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	serverInfo, err := model.GetServerByID(uintID, serverID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(404, gin.H{"error": "Server not found"})
			return
		}
		common.LogDebug(c.Request.Context(), "Log, GetServerByID error: "+err.Error())
		c.JSON(500, gin.H{"error": "Failed to retrieve server information"})
		return
	}

	backups, err := sc.svc.ListBackups(serverInfo.SystemPath)
	if err != nil {
		common.LogDebug(c.Request.Context(), "ListBackups error: "+err.Error())
		c.JSON(500, gin.H{"error": "Failed to list backups"})
		return
	}

	c.JSON(200, gin.H{"backups": backups})
}

type Usages struct {
	CPUUsage    float64 `json:"cpu_usage"`
	MemoryUsage uint64  `json:"memory_usage"`
	Threads     int32   `json:"threads"`
}

func (sc *ServerController) ServerUsage(c *gin.Context) {
	serverID := c.Param("server_id")
	if serverID == "" {
		c.JSON(400, gin.H{"error": "Server ID is required"})
		return
	}

	_, _, uintId, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	if err := model.IsOwner(uintId, serverID); err != nil {
		serverLookupError(c, err)
		return
	}

	usage, err := sc.svc.GetServerUsage(serverID)
	if err != nil {
		if errors.Is(err, service.ErrNotFound) {
			c.JSON(404, gin.H{"error": "Server not found"})
			return
		}
		common.LogDebug(c.Request.Context(), "GetServerUsage error: "+err.Error())
		c.JSON(500, gin.H{"error": "Failed to get server usage"})
		return
	}

	var usageResponse Usages
	usageResponse.CPUUsage = usage.CPU
	usageResponse.MemoryUsage = usage.VMS
	usageResponse.Threads = usage.Threads

	c.JSON(200, gin.H{"usage": usageResponse})
}

func (sc *ServerController) SaveRollBack(c *gin.Context) {
	var req SaveRollBackRequest

	if err := c.ShouldBindJSON(&req); err != nil {
		common.LogDebug(c.Request.Context(), "request binding error: "+err.Error())
		c.JSON(400, gin.H{"error": "Invalid request"})
		return
	}

	_, _, uintID, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	perm, isRoot, status, body := userPermission(uintID)
	if status != 0 {
		c.JSON(status, body)
		return
	}
	if !isRoot && !perm.CanBackUpServer {
		c.JSON(http.StatusForbidden, gin.H{"error": "沒有建立備份的權限", "code": "PERM_BACKUP_DENIED"})
		return
	}

	if err := model.IsOwner(uintID, req.ServerID); err != nil {
		serverLookupError(c, err)
		return
	}

	serverInfo, err := model.GetServerByID(uintID, req.ServerID)
	if err != nil {
		common.LogDebug(c.Request.Context(), "Log, GetServerByID error: "+err.Error())
		serverLookupError(c, err)
		return
	}

	err = sc.svc.RollBackSave(req.ServerID, req.FileName, serverInfo.SystemPath)

	if err != nil {
		if errors.Is(err, service.ErrInvalidBackup) {
			c.JSON(400, gin.H{"error": "Invalid backup", "code": "INVALID_BACKUP"})
			return
		}
		if errors.Is(err, service.ErrInvalidBackupName) {
			c.JSON(400, gin.H{"error": "Invalid backup name", "code": "INVALID_BACKUP_NAME"})
			return
		}
		if errors.Is(err, os.ErrNotExist) {
			c.JSON(404, gin.H{"error": "Backup not found"})
			return
		}
		if !errors.Is(err, service.ErrServerRunning) {
			common.LogError(c.Request.Context(), "RollBackSave error: "+err.Error())
			c.JSON(500, gin.H{"error": "Failed to save server to user"})
			return
		}
		c.JSON(500, gin.H{"error": "Cannot rollback while server is running"})
		return
	}

	c.Status(200)
}

func (sc *ServerController) DeleteBackup(c *gin.Context) {
	_, _, uid, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	perm, isRoot, status, body := userPermission(uid)
	if status != 0 {
		c.JSON(status, body)
		return
	}
	if !isRoot && !perm.CanBackUpServer {
		c.JSON(http.StatusForbidden, gin.H{"error": "沒有刪除備份的權限", "code": "PERM_BACKUP_DENIED"})
		return
	}

	serverInfo, err := model.GetServerByID(uid, c.Param("server_id"))
	if err != nil {
		serverLookupError(c, err)
		return
	}

	switch err := sc.svc.DeleteBackup(c, serverInfo.SystemPath, strings.TrimPrefix(c.Param("file_name"), "/")); {
	case err == nil:
		c.Status(http.StatusOK)
	case errors.Is(err, service.ErrInvalidBackupName):
		c.JSON(400, gin.H{"error": "Invalid backup name", "code": "INVALID_BACKUP_NAME"})
	case errors.Is(err, os.ErrNotExist):
		c.JSON(404, gin.H{"error": "Backup not found"})
	default:
		common.LogError(c.Request.Context(), "DeleteBackup error: "+err.Error())
		c.JSON(500, gin.H{"error": "Failed to delete backup"})
	}
}

func NewServerController(svc *service.ServerService) *ServerController {
	return &ServerController{svc: svc}
}

func parseMemBytes(raw string) (int64, error) {
	s := strings.TrimSpace(strings.ToUpper(raw))
	if s == "" {
		return 0, errors.New("empty memory size")
	}

	unit := int64(1)
	switch {
	case strings.HasSuffix(s, "KB"):
		unit = 1024
		s = strings.TrimSuffix(s, "KB")
	case strings.HasSuffix(s, "K"):
		unit = 1024
		s = strings.TrimSuffix(s, "K")
	case strings.HasSuffix(s, "MB"):
		unit = 1024 * 1024
		s = strings.TrimSuffix(s, "MB")
	case strings.HasSuffix(s, "M"):
		unit = 1024 * 1024
		s = strings.TrimSuffix(s, "M")
	case strings.HasSuffix(s, "GB"):
		unit = 1024 * 1024 * 1024
		s = strings.TrimSuffix(s, "GB")
	case strings.HasSuffix(s, "G"):
		unit = 1024 * 1024 * 1024
		s = strings.TrimSuffix(s, "G")
	case strings.HasSuffix(s, "TB"):
		unit = 1024 * 1024 * 1024 * 1024
		s = strings.TrimSuffix(s, "TB")
	case strings.HasSuffix(s, "T"):
		unit = 1024 * 1024 * 1024 * 1024
		s = strings.TrimSuffix(s, "T")
	}

	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("invalid memory size")
	}
	val, err := strconv.ParseInt(s, 10, 64)
	if err != nil || val < 0 {
		return 0, errors.New("invalid memory size")
	}
	return val * unit, nil
}

func (sc *ServerController) GetServerLog(c *gin.Context) {
	serverID := c.Param("server_id")
	if serverID == "" {
		c.JSON(400, gin.H{"error": "Server ID is required"})
		return
	}

	_, _, uintID, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	serverInfo, err := model.GetServerByID(uintID, serverID)
	if err != nil {
		common.LogDebug(c.Request.Context(), "Log, GetServerByID error: "+err.Error())
		c.JSON(500, gin.H{"error": "Failed to retrieve server log"})
		return
	}

	logs, err := sc.svc.ReadLatestLog(serverInfo.ServerID)
	if err != nil {
		common.LogDebug(c.Request.Context(), "Log, GetServerLog error: "+err.Error())
		c.JSON(500, gin.H{"error": "Failed to retrieve server log"})
		return
	}
	c.JSON(200, gin.H{"logs": logs})
}

func (sc *ServerController) GetStatus(c *gin.Context) {
	// Get the server status
	serverID := c.Param("server_id")
	if serverID == "" {
		c.JSON(400, gin.H{"error": "Server ID is required"})
		return
	}
	status, err := sc.svc.Status(serverID)
	if err != nil {
		common.LogDebug(c.Request.Context(), "Log, GetStatus error: "+err.Error())
		c.JSON(500, gin.H{"error": "Failed to get server status, or server not found."})
		return
	}
	c.JSON(200, gin.H{"status": status})

}

func (sc *ServerController) Start(c *gin.Context) {

	sid := c.Param("server_id")
	if sid == "" {
		c.JSON(400, gin.H{"error": "Server ID is required"})
		return
	}

	_, oid, uintID, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	serverInfo, err := model.GetServerByID(uintID, sid)
	if err != nil {
		common.LogDebug(c.Request.Context(), "Log, GetServerByID error: "+err.Error())
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "Server not found"})
			return
		}
		c.JSON(500, gin.H{"error": "Server start Failed."})
		return
	}
	if status, body, blocked := installStateResponse(serverInfo.InstallStatus); blocked {
		c.JSON(status, body)
		return
	}
	// 兼容舊DB 沒有設定 XMX XMS
	xmxBytes := serverInfo.Xmx
	xmsBytes := serverInfo.Xms
	if xmxBytes < 0 {
		c.JSON(400, gin.H{"error": "Invalid Xmx value"})
		return
	}
	if xmsBytes < 0 {
		c.JSON(400, gin.H{"error": "Invalid Xms value"})
		return
	}
	if xmxBytes == 0 {
		xmxBytes = 2 * 1024 * 1024 * 1024
	}
	if xmsBytes == 0 {
		xmsBytes = 1024 * 1024 * 1024
	}
	if xmsBytes > xmxBytes {
		c.JSON(400, gin.H{"error": "Xms cannot be greater than Xmx"})
		return
	}
	if status, body, blocked := memoryLimitResponse(uintID, xmxBytes); blocked {
		c.JSON(status, body)
		return
	}

	if st, _ := sc.svc.Status(sid); st == "running" {
		c.JSON(http.StatusConflict, gin.H{"error": service.ErrAlreadyRunning.Error()})
		return
	}
	if status, body, blocked := onlineLimitResponse(uintID, sc.svc.OwnerCount(oid)); blocked {
		c.JSON(status, body)
		return
	}

	xmxArg := fmt.Sprintf("%dM", xmxBytes/common.MB)
	xmsArg := fmt.Sprintf("%dM", xmsBytes/common.MB)
	mode, file := service.NormalizeLaunch(serverInfo.LaunchMode, serverInfo.LaunchFile)
	srv, err := sc.svc.Start(sid, oid, serverInfo.SystemPath, service.Launch{
		Java:    service.JavaForMC(c.Request.Context(), serverInfo.MCVersion),
		Mode:    mode,
		File:    file,
		MaxMem:  xmxArg,
		MinMem:  xmsArg,
		JVMArgs: service.SplitJVMArgs(serverInfo.Args),
	})
	if err != nil {
		common.LogDebug(c.Request.Context(), "Log, StartServer error: "+err.Error())
		status, body := startFailureResponse(err)
		if status >= 500 {
			common.LogError(c.Request.Context(), "Log, StartServer error: "+err.Error())
		}
		c.JSON(status, body)
		return
	}
	c.JSON(200, gin.H{"message": "Server started successfully", "server_id": srv.ID})
}

func (sc *ServerController) Stop(c *gin.Context) {
	sid := c.Param("server_id")
	if sid == "" {
		c.JSON(400, gin.H{"error": "Server ID is required"})
		return
	}

	_, _, uintID, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	serverInfo, err := model.GetServerByID(uintID, sid)
	if err != nil {
		common.LogDebug(c.Request.Context(), "Log, GetServerByID error: "+err.Error())
		c.JSON(500, gin.H{"error": "Server Stop Failed."})
		return
	}

	err = sc.svc.Stop(serverInfo.ServerID)
	if err != nil {
		common.LogDebug(c.Request.Context(), "Log, StopServer error: "+err.Error())
		if !errors.Is(err, service.ErrAlreadyRunning) && !errors.Is(err, service.ErrNotFound) && !errors.Is(err, service.ErrMaxReached) {
			common.LogError(c.Request.Context(), "Log, StopServer error: "+err.Error())
		}
		c.JSON(500, gin.H{"error": "Failed Stop Server"})
		return
	}

	c.JSON(200, gin.H{"message": "Server is stopped"})
}

func (sc *ServerController) GetServerProperties(c *gin.Context) {
	sid := c.Param("server_id")
	if sid == "" {
		c.JSON(400, gin.H{"error": "Server ID is required"})
		return
	}

	_, _, uintID, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	serverInfo, err := model.GetServerByID(uintID, sid)
	if err != nil {
		common.LogDebug(c.Request.Context(), "Log, GetServerByID error: "+err.Error())
		c.JSON(500, gin.H{"error": "Server Stop Failed."})
		return
	}

	texts, err := service.GetPropertyText(serverInfo.SystemPath)
	if err != nil {
		common.LogDebug(c.Request.Context(), "Get Property fail. err: "+err.Error())
		c.JSON(500, gin.H{"error": "Failed to get server properties."})
		return
	}
	c.JSON(200, gin.H{"message": "Property Get.", "property": texts})
}

type SendCommandRequest struct {
	Command string `json:"command" binding:"required"`
}

func (sc *ServerController) SendCommand(c *gin.Context) {
	var req SendCommandRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.LogDebug(c.Request.Context(), "request binding error: "+err.Error())
		c.JSON(400, gin.H{"error": "Invalid request"})
		return
	}

	sid := c.Param("server_id")
	if sid == "" {
		c.JSON(400, gin.H{"error": "Server ID is required"})
		return
	}

	_, _, uintID, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	serverInfo, err := model.GetServerByID(uintID, sid)
	if err != nil {
		c.JSON(500, gin.H{"error": "Failed to get server information."})
		return
	}

	err = sc.svc.SendCommand(serverInfo.ServerID, req.Command)
	if err != nil {
		c.JSON(500, gin.H{"error": "Failed to send command to server."})
		return
	}

	c.JSON(200, gin.H{"message": "Command sent successfully."})
}

func (sc *ServerController) Backup(c *gin.Context) {
	sid := c.Param("server_id")
	if sid == "" {
		c.JSON(400, gin.H{"error": "Server ID is required"})
		return
	}

	_, _, uintID, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	perm, isRoot, status, body := userPermission(uintID)
	if status != 0 {
		c.JSON(status, body)
		return
	}
	if !isRoot && !perm.CanBackUpServer {
		c.JSON(http.StatusForbidden, gin.H{"error": "沒有建立備份的權限", "code": "PERM_BACKUP_DENIED"})
		return
	}

	serverInfo, err := model.GetServerByID(uintID, sid)
	if err != nil {
		c.JSON(500, gin.H{"error": "Failed to get server information."})
		return
	}

	err = sc.svc.Backup(serverInfo.ServerID, serverInfo.SystemPath)
	if err == nil && !isRoot {
		var backups []string
		backups, err = sc.svc.ListBackups(serverInfo.SystemPath)
		for int64(len(backups)) > perm.MaxBackUpCount && err == nil {
			err = os.RemoveAll(filepath.Join(serverInfo.SystemPath, "backup", backups[0]))
			backups = backups[1:]
		}
	}

	if err != nil {
		if errors.Is(err, service.ErrNoWorld) {
			c.JSON(409, gin.H{"error": service.ErrNoWorld.Error(), "code": "NO_WORLD"})
			return
		}
		if !errors.Is(err, service.ErrServerRunning) {
			common.LogError(c.Request.Context(), "Backup error: "+err.Error())
		}
		r_id := c.Request.Context().Value(common.RequestIdKey)
		c.JSON(500, gin.H{"error": "Failed to backup server. Request id: " + r_id.(string)})
		return
	}

	c.Status(200)

}

type UploadPropertyRequest struct {
	Texts string `json:"texts" binding:"required"`
}

func (sc *ServerController) UploadProperty(c *gin.Context) {
	var req UploadPropertyRequest

	if err := c.ShouldBindJSON(&req); err != nil {
		common.LogDebug(c.Request.Context(), "request binding error: "+err.Error())
		c.JSON(400, gin.H{"error": "Invalid request"})
		return
	}

	sid := c.Param("server_id")
	if sid == "" {
		c.JSON(400, gin.H{"error": "Server ID is required"})
		return
	}

	_, _, uintID, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	serverInfo, err := model.GetServerByID(uintID, sid)
	if err != nil {
		c.JSON(500, gin.H{"error": "Upload Error"})
		return
	}

	err = service.ReplaceProperty(serverInfo.SystemPath, req.Texts)
	if err != nil {
		c.JSON(500, gin.H{"error": "Upload Error"})
		return
	}

	c.JSON(200, gin.H{"message": "Uploaded."})

}

func (sc *ServerController) DeleteServerById(c *gin.Context) {
	serverID := c.Param("server_id")
	if serverID == "" {
		c.JSON(400, gin.H{"error": "Server ID is required"})
		return
	}

	_, _, id_uint, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(500, gin.H{"error": "Internal Server Error: " + err.Error()})
		return
	}

	err = model.IsOwner(id_uint, serverID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(404, gin.H{"error": "Server not found"})
			return
		}
		c.JSON(500, gin.H{"error": "You are not the owner of this server"})
		return
	}

	serverData, err := model.GetServerByID(id_uint, serverID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(404, gin.H{"error": "Server not found"})
			return
		}
		common.LogDebug(c.Request.Context(), "GetServerByID error: "+err.Error())
		c.JSON(500, gin.H{"error": "Failed to retrieve server information"})
		return
	}

	if isInstalling(serverData.InstallStatus) {
		c.JSON(409, gin.H{"error": "server installation is in progress", "code": "SERVER_INSTALLING"})
		return
	}
	err = sc.svc.DelServer(serverID, serverData.SystemPath)
	if err != nil {
		if errors.Is(err, service.ErrServerRunning) {
			c.JSON(http.StatusConflict, gin.H{"error": "請先停止伺服器", "code": "SERVER_RUNNING"})
			return
		}
		common.LogDebug(c.Request.Context(), "DelServer error: "+err.Error())
		c.JSON(500, gin.H{"error": "Failed to delete server files"})
		return
	}

	err = model.RemoveServerByServerID(id_uint, serverID)
	if err != nil {
		common.LogDebug(c.Request.Context(), "RemoveServerByServerID error: "+err.Error())
		c.JSON(500, gin.H{"error": "Failed to delete server"})
		return
	}

	c.JSON(200, gin.H{"message": "Server deleted successfully"})
}

// Mods Manager

type AddModRequest struct {
	ModID      string `json:"mod_id" binding:"required"`
	VersionID  string `json:"version_id"`
	UseBeta    bool   `json:"use_beta"`
	AutoUpdate bool   `json:"auto_update"` // 是否自動更新
}

func (sc *ServerController) AddMod(c *gin.Context) {
	var req AddModRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(400, gin.H{"error": "Invalid request"})
		return
	}
	sid := c.Param("server_id")
	if sid == "" {
		c.JSON(400, gin.H{"error": "Server ID is required"})
		return
	}
	_, _, userId, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}
	if err := model.IsOwner(userId, sid); err != nil {
		serverLookupError(c, err)
		return
	}
	if status, body, blocked := modLimitResponse(userId, sid); blocked {
		c.JSON(status, body)
		return
	}

	serverData, err := model.GetServerByID(userId, sid)
	if err != nil {
		logger.Debugf("Add mod error, GetServerByID: %v", err)
		c.JSON(500, gin.H{"error": "Failed to retrieve server information"})
		return
	}

	if c.Query("async") == "true" {
		job, err := service.EnqueueModInstall(
			sid,
			serverData.SystemPath,
			serverData.ModLoader,
			serverData.MCVersion,
			req.ModID,
			req.VersionID,
			req.UseBeta,
			req.AutoUpdate,
		)
		if err != nil {
			common.LogError(c.Request.Context(), "install Mod error: "+err.Error())
			c.JSON(500, gin.H{"error": "Failed to add mod."})
			return
		}
		c.JSON(200, gin.H{"job_id": job.ID, "status": job.Status})
		return
	}

	if err := service.EnqueueModInstallAndWait(
		sid,
		serverData.SystemPath,
		serverData.ModLoader,
		serverData.MCVersion,
		req.ModID,
		req.VersionID,
		req.UseBeta,
		req.AutoUpdate,
	); err != nil {
		common.LogError(c.Request.Context(), "install Mod error: "+err.Error())
		c.JSON(500, gin.H{"error": "Failed to add mod."})
		return
	}

	c.JSON(200, gin.H{"message": "mod installed Successfully"})
}

func (sc *ServerController) GetModInstallJob(c *gin.Context) {
	jobID := c.Param("job_id")
	if jobID == "" {
		c.JSON(400, gin.H{"error": "job id is required"})
		return
	}
	_, _, userId, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	if service.IsServerInstallSession(jobID) {
		raw, err := service.GetModpackSession(jobID, userId)
		if err != nil {
			c.JSON(404, gin.H{"error": "job not found"})
			return
		}
		c.Data(200, "application/json", raw)
		return
	}
	job, err := ownedInstallJob(jobID, userId)
	if err != nil {
		c.JSON(404, gin.H{"error": "job not found"})
		return
	}

	c.JSON(200, job)
}

func (sc *ServerController) SubscribeModInstall(c *gin.Context) {
	jobID := c.Param("job_id")
	if jobID == "" {
		c.JSON(400, gin.H{"error": "job id is required"})
		return
	}
	_, _, userId, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	if _, err := ownedInstallJob(jobID, userId); err != nil {
		c.JSON(404, gin.H{"error": "job not found"})
		return
	}

	events, history, unsubscribe, err := service.SubscribeInstallEvents(jobID)
	if err != nil {
		c.JSON(404, gin.H{"error": "job not found"})
		return
	}
	defer unsubscribe()

	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")

	flusher, ok := c.Writer.(http.Flusher)
	if !ok {
		c.JSON(500, gin.H{"error": "streaming unsupported"})
		return
	}

	sendEvent := func(ev service.InstallEvent) error {
		payload, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(c.Writer, "id: %d\n", ev.ID)
		_, _ = fmt.Fprintf(c.Writer, "event: progress\n")
		_, _ = fmt.Fprintf(c.Writer, "data: %s\n\n", payload)
		flusher.Flush()
		return nil
	}

	for _, ev := range history {
		_ = sendEvent(ev)
	}

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-c.Request.Context().Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			_ = sendEvent(ev)
		case <-heartbeat.C:
			_, _ = fmt.Fprintf(c.Writer, ": ping\n\n")
			flusher.Flush()
		}
	}
}

func (sc *ServerController) ToggleMod(c *gin.Context) {
	serverID := c.Param("server_id")
	if serverID == "" {
		c.JSON(400, gin.H{"error": "Invalid server ID"})
		return
	}
	modID := c.Query("mod_id")
	if modID == "" {
		c.JSON(400, gin.H{"error": "Invalid request"})
		return
	}
	_, _, userId, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}
	err = model.IsOwner(userId, serverID)
	if err != nil {
		serverLookupError(c, err)
		return
	}

	serverData, err := model.GetServerByID(userId, serverID)
	if err != nil {
		logger.Errorf("Disable mod error, GetServerByID: %v, ReqId: %s", err, reqid(c))
		c.JSON(500, gin.H{"error": "Failed to retrieve server information"})
		return
	}

	rid := reqid(c) // for log

	// DB get mod file
	modFile := model.ModFileName(serverID, modID)
	if modFile == "" {
		c.JSON(500, gin.H{"error": "Mod File Not Found or error"})
		return
	}
	modPath := filepath.Join(serverData.SystemPath, "mods", modFile)
	var f func(sid, mid, mp string) error

	if ok, err := model.ModIsEnable(serverID, modID); err != nil {
		logger.Errorf("Disable mod error, \nat model\a at ModIsEnable \n Error: %v, ReqId: %s", err, rid)
		c.JSON(500, gin.H{"error": "Failed to toggle mod."})
		return
	} else if !ok {
		f = sc.svc.EnableMod
	} else {
		f = sc.svc.DisableMod
	}

	if err := f(serverID, modID, modPath); err != nil {
		logger.Errorf("Disable mod error: %v, ReqId: %s", err, rid)
		c.JSON(500, gin.H{"error": "Failed to disable mod."})
		return
	}

	c.JSON(200, gin.H{"message": "mod toggle successfully"})
}

func (sc *ServerController) ListMod(c *gin.Context) {
	serverID := c.Param("server_id")
	if serverID == "" {
		c.JSON(400, gin.H{"error": "Invalid server ID"})
		return
	}

	_, _, userId, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	if err := model.IsOwner(userId, serverID); err != nil {
		logger.Errorf("List mod error, \n at model IsOwner %v", err)
		serverLookupError(c, err)
		return
	}
	var modData []model.ServerMod
	modData, err = model.ListMods(serverID)
	if err != nil {
		logger.Errorf("List mod error, \n at model ListMods %v", err)
		c.JSON(500, gin.H{"error": "Failed to retrieve server information"})
		return
	}

	type modInfo struct {
		Name         string `json:"name"`
		ModID        string `json:"mod_id"`
		Version      string `json:"version"`
		Enabled      bool   `json:"enabled"`
		GameVersions string `json:"game_versions"`

		IconURL    string `json:"icon_url"`
		Summary    string `json:"summary"`
		Categories string `json:"categories"`
	}
	resp := make([]modInfo, 0, len(modData))
	for _, sm := range modData {
		name := sm.Mod.Name
		if name == "" {
			name = sm.ModID
			if model.IsLocalModID(sm.ModID) || name == "" {
				name = sm.Filename
			}
		}
		version := sm.Version.VersionNumber
		if version == "" {
			version = sm.Version.VersionName
		}
		if version == "" {
			version = sm.VersionID
		}
		gameVersions := sm.Version.GameVersions

		resp = append(resp, modInfo{
			Name:         name,
			ModID:        sm.ModID,
			Version:      version,
			Enabled:      sm.Enabled,
			GameVersions: gameVersions,
			IconURL:      sm.Mod.IconURL,
			Summary:      sm.Mod.Summary,
			Categories:   sm.Mod.Categories,
		})
	}

	c.JSON(200, gin.H{"data": resp})
}

func (sc *ServerController) DelMod(c *gin.Context) {
	serverID := c.Param("server_id")
	if serverID == "" {
		c.JSON(400, gin.H{"error": "Invalid server ID"})
		return
	}

	modID := c.Query("mod_id")
	if modID == "" {
		c.JSON(400, gin.H{"error": "Invalid request"})
		return
	}

	_, _, userId, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	err = model.IsOwner(userId, serverID)
	if err != nil {
		serverLookupError(c, err)
		return
	}
	serverData, err := model.GetServerByID(userId, serverID)
	if err != nil {
		serverLookupError(c, err)
		return
	}
	fileName := model.ModFileName(serverID, modID)
	modPath := filepath.Join(serverData.SystemPath, "mods", fileName)

	if err := sc.svc.DeleteMod(serverID, modID, modPath); err != nil {
		logger.Errorf("Delete mod error, \n	at service DeleteMod %v", err)
		c.JSON(500, gin.H{"error": "Failed to delete mod."})
		return
	}
	c.JSON(200, gin.H{"message": "mod deleted successfully"})
}

func (sc *ServerController) UpdateMod(c *gin.Context) {
	serverID := c.Param("server_id")
	if serverID == "" {
		c.JSON(400, gin.H{"error": "Invalid server ID"})
		return
	}

	modID := c.Query("mod_id")
	if modID == "" {
		c.JSON(400, gin.H{"error": "Invalid request"})
		return
	}

	_, _, userId, err := getPayloadAndId(c)
	if err != nil {
		c.JSON(401, gin.H{"error": "Unauthorized"})
		return
	}

	err = model.IsOwner(userId, serverID)
	if err != nil {
		serverLookupError(c, err)
		return
	}
	serverData, err := model.GetServerByID(userId, serverID)
	if err != nil {
		logger.Errorf("Update mod error, \n at model GetServerByID %v", err)
		c.JSON(500, gin.H{"error": "Failed to retrieve server information"})
		return
	}
	modInf, err := model.GetServerMod(serverID, modID)
	if err != nil {
		logger.Errorf("Update mod error, \n at model GetServerMod %v", err)
		c.JSON(500, gin.H{"error": "Failed to retrieve server information"})
		return
	}

	if modInf.ModID == "" || model.IsLocalModID(modInf.ModID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": model.ErrModMetadataUnavailable.Error()})
		return
	}

	modPath := filepath.Join(serverData.SystemPath, "mods", modInf.Filename)
	err = sc.svc.UpdateMod(serverID, modID, serverData.SystemPath, modPath, serverData.ModLoader, serverData.MCVersion, modInf.AutoUpdate)
	if err != nil {
		logger.Errorf("Update mod error, \n at service UpdateMod %v", err)
		c.JSON(500, gin.H{"error": "Failed to update mod."})
		return
	}

	c.JSON(200, gin.H{"message": "mod updated successfully"})
}
