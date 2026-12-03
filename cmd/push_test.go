//go:build !disable_api
// +build !disable_api

package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/myml/linglong-tools/v2/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestPushRun(t *testing.T) {
	assert := require.New(t)
	pushArgs := PushArgs{
		RepoName:    DefaultRepoName,
		RepoChannel: DefaultChannel,
	}
	var metaInfo types.LayerFileMetaInfo
	metaInfo.Info.Appid = "test"
	metaInfo.Info.Arch = append(metaInfo.Info.Arch, "amd64")
	fname := genLayerFile(assert, metaInfo)

	pushArgs.PrintStatus = true
	// 模拟api服务
	fakeToken := "jwt_token_xxx"
	http.HandleFunc("/api/v1/sign-in", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		// nolint
		json.NewEncoder(w).Encode(map[string]interface{}{"data": map[string]string{"token": fakeToken}})
	})
	http.HandleFunc("/api/v1/upload-tasks", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Token") != fakeToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		// nolint
		json.NewEncoder(w).Encode(map[string]interface{}{"data": map[string]string{"id": "upload_taskid_xxx"}})
	})
	http.HandleFunc("/api/v1/upload-tasks/upload_taskid_xxx/layer", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Token") != fakeToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	})
	http.HandleFunc("/api/v1/upload-tasks/upload_taskid_xxx/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Token") != fakeToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		// nolint
		json.NewEncoder(w).Encode(map[string]interface{}{"data": map[string]string{"status": string(UploadTaskStatusComplete)}})
	})
	server := http.Server{Addr: ":12312", Handler: http.DefaultServeMux}
	go func() {
		pushArgs.File = fname
		pushArgs.RepoUrl = "http://test:pwd@127.0.0.1:12312"
		// 测试推送
		err := PushRun(context.Background(), pushArgs)
		assert.NoError(err)
		// 停止http服务
		err = server.Shutdown(context.Background())
		assert.NoError(err)
	}()
	// 开始http服务
	err := server.ListenAndServe()
	assert.ErrorIs(err, http.ErrServerClosed)
}

// TestPushRunWithTrailingSlash 复现并验证结尾斜杠导致的 404 问题。
// 同时覆盖服务部署在子路径下的场景。
func TestPushRunWithTrailingSlash(t *testing.T) {
	for _, prefix := range []string{"", "/linglong"} {
		prefix := prefix
		name := "root"
		if prefix != "" {
			name = "subpath"
		}
		t.Run(name, func(t *testing.T) {
			assert := require.New(t)
			var metaInfo types.LayerFileMetaInfo
			metaInfo.Info.Appid = "test"
			metaInfo.Info.Version = "1.0.0"
			metaInfo.Info.Arch = append(metaInfo.Info.Arch, "amd64")
			fname := genLayerFile(assert, metaInfo)
			defer os.Remove(fname)

			const (
				fakeToken = "jwt_token_xxx"
				taskID    = "upload_taskid_xxx"
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// 真实服务端会把 "//api/v1/..." 当作不存在的路径
				if strings.HasPrefix(r.URL.Path, "//") {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodPost && r.URL.Path == prefix+"/api/v1/sign-in":
					// nolint
					json.NewEncoder(w).Encode(map[string]interface{}{"data": map[string]string{"token": fakeToken}})
				case r.Method == http.MethodPost && r.URL.Path == prefix+"/api/v1/upload-tasks":
					// nolint
					json.NewEncoder(w).Encode(map[string]interface{}{"data": map[string]string{"id": taskID}})
				case r.Method == http.MethodPut && r.URL.Path == prefix+"/api/v1/upload-tasks/"+taskID+"/layer":
				case r.Method == http.MethodGet && r.URL.Path == prefix+"/api/v1/upload-tasks/"+taskID+"/status":
					// nolint
					json.NewEncoder(w).Encode(map[string]interface{}{"data": map[string]string{"status": string(UploadTaskStatusComplete)}})
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			args := PushArgs{
				File:        fname,
				RepoUrl:     srv.URL + prefix + "/",
				RepoName:    DefaultRepoName,
				RepoChannel: DefaultChannel,
			}
			assert.NoError(PushRun(context.Background(), args))
		})
	}
}
