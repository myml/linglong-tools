//go:build !disable_api
// +build !disable_api

package cmd

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"

	"github.com/myml/linglong-tools/v2/internal/apiserver"
)

const (
	DefaultRepoUrl  = "https://mirror-repo-linglong.deepin.com"
	DefaultRepoName = "stable"
	DefaultChannel  = "main"
	DefaultModule   = "binary"
	DefaultArch     = "x86_64"
)

// parseRepoURL 解析并校验仓库地址。
// 去掉结尾的 "/"，避免拼接 API 路径后产生 "//api/v1/..." 这样的双斜杠，
// 部分服务端会把这种路径当成非法路径直接返回 404。
func parseRepoURL(repoURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(repoURL))
	if err != nil {
		return nil, fmt.Errorf("parse repo url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("parse repo url: unsupported scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("parse repo url: host is empty")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u, nil
}

// 初始化API，如果login为false，token返回空
func initAPIClient(repoUrl string, login bool) (client *apiserver.ClientAPIService, token *string, err error) {
	u, err := parseRepoURL(repoUrl)
	if err != nil {
		return nil, nil, err
	}

	cfg := apiserver.NewConfiguration()
	cfg.Servers[0].URL = u.String()
	api := apiserver.NewAPIClient(cfg)
	if login {
		username, password := os.Getenv("LINGLONG_USERNAME"), os.Getenv("LINGLONG_PASSWORD")
		if u.User != nil {
			username = u.User.Username()
			password, _ = u.User.Password()
		}
		authReq := apiserver.RequestAuth{Username: &username, Password: &password}
		loginResp, _, err := api.ClientAPI.SignIn(context.Background()).Data(authReq).Execute()
		if err != nil {
			return nil, nil, fmt.Errorf("sign in: %w", err)
		}
		if loginResp.GetData().Token == nil {
			return nil, nil, fmt.Errorf("token is null: %s", loginResp.GetMsg())
		}
		return api.ClientAPI, loginResp.Data.Token, nil
	}
	return api.ClientAPI, nil, nil
}
