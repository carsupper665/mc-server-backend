package controller

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"go-backend/common"
	"go-backend/model"
	"go-backend/service"

	"github.com/gin-gonic/gin"
)

func TestDeleteBackup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	setupCreateLimitDB(t)
	owner := createLimitUser(t, common.RoleVipMemberUser)
	other := createLimitUser(t, common.RoleRootUser)
	denied := createLimitUser(t, common.RoleMemberUser)
	seedOwnedServer(t, owner.ID, "owned", 0, 0)
	workDir := t.TempDir()
	if err := model.DB.Model(&model.UserMinecraftServer{}).Where("server_id = ?", "owned").Update("system_path", workDir).Error; err != nil {
		t.Fatal(err)
	}
	const name = "20261114_120000"
	const keptName = "20261115_120000"
	const linkName = "20261116_120000"
	backupDir := filepath.Join(workDir, "backup")
	for _, entry := range []string{name, keptName} {
		dir := filepath.Join(backupDir, entry)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "level.dat"), []byte(entry), 0600); err != nil {
			t.Fatal(err)
		}
	}
	linkErr := os.Symlink(filepath.Join(backupDir, keptName), filepath.Join(backupDir, linkName))

	sc := NewServerController(service.NewServerService(&service.ServerManager{}))
	const api = "/api/v1/server"
	request := func(uid uint, method, url string) *httptest.ResponseRecorder {
		r := gin.New()
		r.Use(common.TxGuard(), func(c *gin.Context) {
			c.Set("uintId", uid)
			c.Set("stringId", "test-user")
			c.Set("payload", map[string]any{})
		})
		r.DELETE(api+"/backup/:server_id/*file_name", sc.DeleteBackup)
		r.GET(api+"/list/backup/:server_id", sc.ListServerBackup)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, api+url, nil))
		return w
	}
	checkBackup := func(name string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(backupDir, name, "level.dat"))
		if err != nil || string(data) != name {
			t.Fatalf("backup %s changed: %q, %v", name, data, err)
		}
	}

	for _, test := range []struct {
		name   string
		uid    uint
		server string
		file   string
		status int
		body   string
	}{
		{"denied before ownership and validation", denied.ID, "missing", "bad", 403, `{"code":"PERM_BACKUP_DENIED","error":"沒有刪除備份的權限"}`},
		{"other owner", other.ID, "owned", name, 404, `{"error":"Server not found"}`},
		{"unknown server", owner.ID, "missing", name, 404, `{"error":"Server not found"}`},
		{"invalid segment", owner.ID, "owned", "bad", 400, `{"code":"INVALID_BACKUP_NAME","error":"Invalid backup name"}`},
		{"encoded slash", owner.ID, "owned", "bad%2Fpath", 400, `{"code":"INVALID_BACKUP_NAME","error":"Invalid backup name"}`},
		{"backslash", owner.ID, "owned", "bad%5Cpath", 400, `{"code":"INVALID_BACKUP_NAME","error":"Invalid backup name"}`},
		{"symlink", owner.ID, "owned", linkName, 400, `{"code":"INVALID_BACKUP_NAME","error":"Invalid backup name"}`},
		{"missing backup", owner.ID, "owned", "20261117_120000", 404, `{"error":"Backup not found"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.file == linkName && linkErr != nil {
				t.Skipf("symlink unavailable: %v", linkErr)
			}
			w := request(test.uid, http.MethodDelete, "/backup/"+test.server+"/"+test.file)
			if w.Code != test.status || w.Body.String() != test.body {
				t.Fatalf("status=%d body=%s", w.Code, w.Body)
			}
			checkBackup(name)
			checkBackup(keptName)
		})
	}

	w := request(owner.ID, http.MethodDelete, "/backup/owned/"+name)
	if w.Code != http.StatusOK {
		t.Fatalf("delete status=%d body=%s", w.Code, w.Body)
	}
	if _, err := os.Lstat(filepath.Join(backupDir, name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted backup: %v", err)
	}
	checkBackup(keptName)
	w = request(owner.ID, http.MethodGet, "/list/backup/owned")
	var body struct{ Backups []string }
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK || !reflect.DeepEqual(body.Backups, []string{keptName}) {
		t.Fatalf("list status=%d body=%s err=%v", w.Code, w.Body, err)
	}
}
