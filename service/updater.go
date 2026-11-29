package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go-backend/common"
	"go-backend/model"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	curr = "main.exe"
	repo = "carsupper665/mc-server-backend"
)

var logPath = flag.String("update-log-name", "update", "specify the log name")
var checkerLog = flag.String("updater-log-name", "update_checker", "specify the log name")
var (
	ErrAlreadyLatest  = errors.New("already updated")
	ErrUpdateDisabled = errors.New("auto update is disabled")
	ErrAlreadyStarted = errors.New("update checker already started")
	ErrHashMismatch   = errors.New("downloaded file hash mismatch")
	ErrNoUpdateAsset  = errors.New("release has no usable " + curr + " asset")
)

type status struct {
	running bool
	mu      sync.RWMutex
}

func (s *status) IsRunning() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.running
}

func (s *status) SetRunning(r bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = r
}

var UpdaterStatus = &status{
	running: false,
	mu:      sync.RWMutex{},
}

type release struct {
	TagName     string    `json:"tag_name"`
	HTMLURL     string    `json:"html_url"`
	Prerelease  bool      `json:"prerelease"`
	Draft       bool      `json:"draft"`
	PublishedAt time.Time `json:"published_at"`
	Assets      []struct {
		Name               string `json:"name"`
		Digest             string `json:"digest"`
		BrowserDownloadURL string `json:"browser_download_url"`
	} `json:"assets"`
}

type UpdateLogger struct {
	console io.Writer
	file    io.Writer
	strip   *regexp.Regexp
}

func (u *UpdateLogger) Write(p []byte) (n int, err error) {
	if _, err = u.console.Write(p); err != nil {
		return len(p), err
	}
	clean := u.strip.ReplaceAll(p, []byte(""))
	if _, err = u.file.Write(clean); err != nil {
		return len(p), err
	}
	return len(p), nil
}

func (u *UpdateLogger) Info(msg string) {
	_, _ = fmt.Fprintf(u, "%s%s|%s \n", common.ColorBrightGreen+"[UPDT][INFO]", common.ColorReset, msg)
}

func (u *UpdateLogger) Error(msg string) {
	_, _ = fmt.Fprintf(u, "%s%s|%s \n", common.ColorRed+"[UPDT][ERROR]", common.ColorReset, msg)
	_ = model.WriteUpdateErrorLog(msg)
}

func (u *UpdateLogger) Close() error {
	if fileCloser, ok := u.file.(io.Closer); ok {
		return fileCloser.Close()
	}
	return nil
}

func newLogger(console, file io.Writer) *UpdateLogger {
	return &UpdateLogger{
		console: console,
		file:    file,
		strip:   regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`),
	}
}

//func getLogger(logFile string) *UpdateLogger {
//	if *common.LogDir != "" {
//		logFilePath := fmt.Sprintf("%s/%s", *common.LogDir, logFile)
//		file, err := os.OpenFile(logFilePath, os.O_TRUNC|os.O_CREATE|os.O_WRONLY, 0644)
//		if err != nil {
//			log.Fatal("failed to open log file:", err)
//		}
//		stdout := colorable.NewColorableStdout()
//		return newLogger(stdout, file)
//	}
//	return nil
//}

// performUpdate 執行更新檢查和下載
func performUpdate(ctx context.Context, busy func() bool, logger *common.SysLogger) error {
	enabled := common.GetEnvOrDefaultBool("AUTO_UPDATE", false)
	if enabled && runtime.GOOS != "windows" {
		logger.Info("Auto update is available on Windows only")
		return ErrUpdateDisabled
	}
	_ = model.SetLastCheck(time.Now())

	UpdaterStatus.mu.Lock()
	if UpdaterStatus.running {
		UpdaterStatus.mu.Unlock()
		logger.Info("update already running, skipping...")
		return ErrAlreadyStarted
	}
	UpdaterStatus.running = true
	UpdaterStatus.mu.Unlock()
	defer UpdaterStatus.SetRunning(false)

	if !enabled {
		_ = model.SetStatus("auto update disabled")
		return ErrUpdateDisabled
	}

	// 獲取最新版本
	var r *release
	var err error

	if !common.UseBetaVersion {
		r, err = fetchLatestRelease(logger)
		if err != nil {
			return err
		}
	} else {
		r, err = fetchLatestBeta(logger)
		if err != nil {
			return err
		}
	}

	if err := requireNewerRelease(r.TagName, common.Version+common.Build); err != nil {
		if errors.Is(err, ErrAlreadyLatest) {
			_ = model.SetStatus("latest version")
		}
		return err
	}

	executable, err := os.Executable()
	if err != nil {
		return err
	}
	state, err := readUpdateState(executable)
	if err != nil {
		return fmt.Errorf("read update state: %w", err)
	}
	if state.skips(r.TagName) {
		logger.Infof("Skipping installed or rolled back version %s", r.TagName)
		return ErrAlreadyLatest
	}

	// 下載並應用更新
	logger.Info("New version available: " + r.TagName)
	dlUrl, hashString, err := pickUpdateAsset(r)
	if err != nil {
		logger.Error(err.Error())
		_ = model.SetStatus("update failed")
		return err
	}

	err = downloadAndApplyUpdate(ctx, dlUrl, hashString, filepath.Dir(executable), logger, func(staged string) error {
		if err := waitForUpdateIdle(ctx, busy, 5*time.Minute); err != nil {
			return err
		}
		return applyUpdate(executable, staged, r.TagName, state)
	})
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			_ = model.SetStatus("update failed")
		}
		return err
	}

	_ = model.SetStatus("updated to " + r.TagName)
	_ = model.UpdateTime()
	_ = model.ClearUpdateError()

	return nil
}

// pickUpdateAsset 找 release 裡名為 main.exe 且帶 sha256 digest 的檔案。
// release 沒附執行檔時回傳錯誤，不能 panic 擋住啟動。
func pickUpdateAsset(r *release) (url, hash string, err error) {
	for _, a := range r.Assets {
		if !strings.EqualFold(a.Name, curr) {
			continue
		}
		hash = strings.TrimPrefix(a.Digest, "sha256:")
		if a.BrowserDownloadURL == "" || hash == "" || hash == a.Digest {
			return "", "", fmt.Errorf("%w: %s missing url or sha256 digest", ErrNoUpdateAsset, r.TagName)
		}
		return a.BrowserDownloadURL, hash, nil
	}
	return "", "", fmt.Errorf("%w: %s", ErrNoUpdateAsset, r.TagName)
}

// CheckForUpdates 初次啟動時的更新檢查
func CheckForUpdates(ctx context.Context, busy func() bool) error {
	logger, err := common.NewSysLogger("updater", logPath, 50000)
	if logger == nil || err != nil {
		_ = model.WriteUpdateErrorLog("startup logger failed")
		return errors.New("startup logger failed")
	}

	err = performUpdate(ctx, busy, logger)
	if errors.Is(err, context.Canceled) {
		// The startup caller treats disabled updates as a quiet skip.
		return ErrUpdateDisabled
	}
	return err
}

// fetchLatestRelease 獲取最新版本資訊
func fetchLatestRelease(logger *common.SysLogger) (*release, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", repo)

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		logger.Error("failed to fetch release info: " + err.Error())
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("unexpected status: %s", resp.Status)
		logger.Error(err.Error())
		return nil, err
	}

	var r release
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		logger.Error("failed to decode response: " + err.Error())
		return nil, err
	}

	return &r, nil
}

// fetchLatestBeta 獲取最新 beta 版本資訊
func fetchLatestBeta(logger *common.SysLogger) (*release, error) {
	url := fmt.Sprintf("https://api.github.com/repos/%s/releases", repo)

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		logger.Error("failed to fetch beta release info: " + err.Error())
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("unexpected status: %s", resp.Status)
		logger.Error(err.Error())
		return nil, err
	}

	var releases []release
	if err := json.NewDecoder(resp.Body).Decode(&releases); err != nil {
		logger.Error("failed to decode response: " + err.Error())
		return nil, err
	}
	if len(releases) == 0 {
		return nil, errors.New("no releases found")
	}

	var latest *release
	for i := range releases {
		r := &releases[i]
		if r.Draft {
			continue
		}
		if !r.Prerelease && !strings.Contains(strings.ToLower(r.TagName), "beta") {
			continue
		}
		if latest == nil || r.PublishedAt.After(latest.PublishedAt) {
			latest = r
		}
	}

	if latest == nil {
		return nil, errors.New("no beta release found")
	}

	return latest, nil
}

func downloadAndApplyUpdate(ctx context.Context, url, expectedHash, dir string, logger *common.SysLogger, apply func(string) error) error {
	logger.Info("Downloading update...")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 30 * time.Minute}
	resp, err := client.Do(req)
	if err != nil {
		logger.Error("failed to download: " + err.Error())
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("unexpected status: %s", resp.Status)
		logger.Error(err.Error())
		return err
	}

	tmpFile, err := os.Create(filepath.Join(dir, "main_new.exe"))
	if err != nil {
		logger.Error("failed to create temp file: " + err.Error())
		return err
	}
	defer os.Remove(tmpFile.Name())
	defer tmpFile.Close()

	hasher := sha256.New()
	writer := io.MultiWriter(tmpFile, hasher)

	written, err := io.Copy(writer, resp.Body)
	if err != nil {
		logger.Error("failed to save update: " + err.Error())
		return err
	}

	logger.Info(fmt.Sprintf("Downloaded %d bytes", written))

	// 同步到磁碟
	if err := tmpFile.Sync(); err != nil {
		logger.Error("failed to sync: " + err.Error())
		return err
	}

	// 驗證 hash
	hashSum := fmt.Sprintf("%x", hasher.Sum(nil))
	if hashSum != expectedHash {
		logger.Error(fmt.Sprintf("hash mismatch: expected %s got %s", expectedHash, hashSum))
		return ErrHashMismatch
	}

	logger.Info("Hash verified successfully")

	// 關閉檔案
	if err := tmpFile.Close(); err != nil {
		logger.Error("failed to close temp file: " + err.Error())
		return err
	}
	return apply(tmpFile.Name())
}

func waitForUpdateIdle(ctx context.Context, busy func() bool, interval time.Duration) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil && busy() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	return ctx.Err()
}

func BuildUpdateChecker(ctx context.Context, busy func() bool, onUpdateSuccess func()) func() error {
	return func() error {
		logger, err := common.NewSysLogger("checker", checkerLog, 50000)
		if logger == nil || err != nil {
			common.SysError("failed to start update checker logger")
			return errors.New("failed to start update checker logger")
		}

		logger.Info("Running scheduled update check...")

		if err := performUpdate(ctx, busy, logger); err != nil {
			if errors.Is(err, ErrAlreadyLatest) {
				logger.Info("Already at latest version")
			} else if errors.Is(err, ErrUpdateDisabled) {
				logger.Info("Auto update is disabled")
			} else if !errors.Is(err, context.Canceled) {
				logger.Error("Update check failed: " + err.Error())
			}
		} else {
			// 更新成功
			logger.Info("Update successful! Triggering restart...")
			if onUpdateSuccess != nil {
				onUpdateSuccess()
			}
			return nil
		}
		return nil
	}
}
