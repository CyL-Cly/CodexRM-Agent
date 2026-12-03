// Package qqbot implements the QQ Open Platform onboarding and private chat APIs.
package qqbot

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

// Protocol reference: tencent-connect/qqbot-agent-sdk (onboard.py and constants.py).
const (
	portal     = "https://q.qq.com"
	createPath = "/lite/create_bind_task"
	pollPath   = "/lite/poll_bind_result"
)

var (
	ErrExpired    = errors.New("QQ 扫码已过期，请重新生成二维码")
	appIDPattern  = regexp.MustCompile(`^[0-9]{1,24}$`)
	openIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	secretPattern = regexp.MustCompile(`^[A-Za-z0-9_+/=-]{1,256}$`)
)

type Credentials struct {
	AppID     string `json:"appId"`
	AppSecret string `json:"appSecret"`
	Owner     string `json:"ownerOpenId"`
}

func (c Credentials) Validate() error {
	if !appIDPattern.MatchString(c.AppID) || !secretPattern.MatchString(c.AppSecret) || !openIDPattern.MatchString(c.Owner) {
		return errors.New("QQ 未返回有效的机器人凭据或扫码者 OpenID；未授权任何 QQ 用户")
	}
	return nil
}

// Bind waits on the official page, which lets the user create or select a bot.
// Only the QR URL is passed to display; the decryption key stays with this task.
func Bind(ctx context.Context, display func(string) error) (Credentials, error) {
	return bind(ctx, platformHTTP(), portal, 2*time.Second, display)
}

func bind(ctx context.Context, client *http.Client, base string, interval time.Duration, display func(string) error) (Credentials, error) {
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return Credentials{}, err
	}
	var task struct {
		ID string `json:"task_id"`
	}
	if err := bindRequest(ctx, client, base+createPath, map[string]string{"key": base64.StdEncoding.EncodeToString(key[:])}, &task); err != nil {
		return Credentials{}, err
	}
	if task.ID == "" || len(task.ID) > 256 {
		return Credentials{}, errors.New("QQ 未返回有效的扫码任务")
	}
	qr := portal + "/qqbot/openclaw/connect.html?_wv=2&task_id=" + url.QueryEscape(task.ID)
	if err := display(qr); err != nil {
		return Credentials{}, err
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return Credentials{}, ctx.Err()
		case <-ticker.C:
		}
		var result struct {
			Status *int            `json:"status"`
			AppID  json.RawMessage `json:"bot_appid"`
			Secret string          `json:"bot_encrypt_secret"`
			Owner  string          `json:"user_openid"`
		}
		if err := bindRequest(ctx, client, base+pollPath, map[string]string{"task_id": task.ID}, &result); err != nil {
			return Credentials{}, err
		}
		if result.Status == nil {
			return Credentials{}, errors.New("QQ 未返回扫码状态")
		}
		switch *result.Status {
		case 0, 1:
			continue
		case 3:
			return Credentials{}, ErrExpired
		case 2:
			var id string
			if json.Unmarshal(result.AppID, &id) != nil {
				id = string(result.AppID)
			}
			secret, err := decryptSecret(key[:], result.Secret)
			if err != nil {
				return Credentials{}, err
			}
			creds := Credentials{AppID: id, AppSecret: secret, Owner: result.Owner}
			if err := creds.Validate(); err != nil {
				return Credentials{}, err
			}
			return creds, nil
		default:
			return Credentials{}, errors.New("QQ 返回了未知的扫码状态")
		}
	}
}

func decryptSecret(key []byte, encoded string) (string, error) {
	invalid := errors.New("无法验证 QQ 返回的加密凭据")
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", invalid
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", invalid
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil || len(raw) < gcm.NonceSize()+gcm.Overhead() {
		return "", invalid
	}
	size := gcm.NonceSize()
	plain, err := gcm.Open(nil, raw[:size], raw[size:], nil)
	if err != nil {
		return "", invalid
	}
	return string(plain), nil
}

func bindRequest(ctx context.Context, client *http.Client, endpoint string, input, output any) error {
	var response struct {
		Code *int            `json:"retcode"`
		Data json.RawMessage `json:"data"`
	}
	if err := requestJSON(ctx, client, http.MethodPost, endpoint, "", input, &response); err != nil {
		return err
	}
	if response.Code == nil {
		return errors.New("QQ 返回了无效的扫码响应")
	}
	if *response.Code != 0 {
		return fmt.Errorf("QQ 扫码接口返回错误（%d）", *response.Code)
	}
	if len(response.Data) == 0 || string(response.Data) == "null" || json.Unmarshal(response.Data, output) != nil {
		return errors.New("QQ 返回了无效的扫码数据")
	}
	return nil
}

func platformHTTP() *http.Client {
	return &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// Do not propagate provider response bodies, URLs, or submitted credentials to
// logs or the settings API. Only an HTTP status and numeric QQ error are safe.
type statusError struct{ http, code int }

func (e *statusError) Error() string {
	if e.code != 0 {
		return fmt.Sprintf("QQ 接口返回 HTTP %d（%d）", e.http, e.code)
	}
	return fmt.Sprintf("QQ 接口返回 HTTP %d", e.http)
}

func requestJSON(ctx context.Context, client *http.Client, method, endpoint, auth string, input, output any) error {
	var body io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return errors.New("无法编码 QQ 请求")
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return errors.New("无法创建 QQ 请求")
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "CodexRM-QQBot/1")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("无法连接 QQ 官方服务，请检查网络后重试")
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, (256<<10)+1))
	if err != nil || len(data) > 256<<10 {
		return errors.New("无法读取 QQ 服务响应")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var failure struct {
			Code int `json:"code"`
		}
		_ = json.Unmarshal(data, &failure)
		return &statusError{res.StatusCode, failure.Code}
	}
	if output != nil && json.Unmarshal(data, output) != nil {
		return errors.New("QQ 返回了无效的响应")
	}
	return nil
}
