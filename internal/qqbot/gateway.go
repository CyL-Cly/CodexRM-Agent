package qqbot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const (
	tokenURL             = "https://bots.qq.com/app/getAppAccessToken"
	apiBase              = "https://api.sgroup.qq.com"
	privateMessageIntent = 1 << 25 // QQ Open Platform: GROUP_AND_C2C_EVENT
)

type Message struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	Author  struct {
		OpenID string `json:"user_openid"`
		Bot    bool   `json:"bot"`
	} `json:"author"`
	sequence atomic.Int32 // passive reply sequence, shared by all replies to this event
}

type Status struct {
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

type Client struct {
	creds             Credentials
	http              *http.Client
	apiBase, tokenURL string
	dialer            websocket.Dialer
	allowGateway      func(string) bool

	tokenMu     sync.Mutex
	token       string
	tokenExpiry time.Time
	status      atomic.Pointer[Status]
}

func NewClient(creds Credentials) *Client {
	c := &Client{creds: creds, http: platformHTTP(), apiBase: apiBase, tokenURL: tokenURL,
		dialer: websocket.Dialer{Proxy: http.ProxyFromEnvironment, HandshakeTimeout: 12 * time.Second}, allowGateway: officialGateway}
	c.setStatus("connecting", nil)
	return c
}

func (c *Client) Status() Status { return *c.status.Load() }

func (c *Client) setStatus(state string, err error) {
	status := &Status{State: state}
	if err != nil {
		status.Error = err.Error()
	}
	c.status.Store(status)
}

func (c *Client) authorization(ctx context.Context) (string, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if c.token != "" && time.Now().Before(c.tokenExpiry) {
		return c.token, nil
	}
	var response struct {
		Token   string          `json:"access_token"`
		Expires json.RawMessage `json:"expires_in"`
		Code    int             `json:"code"`
	}
	if err := requestJSON(ctx, c.http, http.MethodPost, c.tokenURL, "", map[string]string{"appId": c.creds.AppID, "clientSecret": c.creds.AppSecret}, &response); err != nil {
		return "", err
	}
	seconds, err := strconv.Atoi(strings.Trim(string(response.Expires), `"`))
	if err != nil || seconds <= 0 || seconds > 86400 || response.Token == "" || strings.ContainsAny(response.Token, " \r\n\t") {
		return "", fmt.Errorf("QQ 未签发访问令牌（%d），请检查机器人是否仍已授权", response.Code)
	}
	c.token = "QQBot " + response.Token
	c.tokenExpiry = time.Now().Add(time.Duration(seconds-min(seconds/2, 60)) * time.Second)
	return c.token, nil
}

func (c *Client) clearToken(previous string) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if c.token == previous {
		c.token = ""
	}
}

func isUnauthorized(err error) bool {
	var status *statusError
	return errors.As(err, &status) && status.http == http.StatusUnauthorized
}

func (c *Client) Reply(ctx context.Context, message *Message, text string) error {
	if message.Author.OpenID != c.creds.Owner || message.Author.Bot || !validMessageID(message.ID) {
		return errors.New("QQ 私聊消息未授权")
	}
	seq := message.sequence.Add(1)
	if seq > 5 {
		return errors.New("QQ 同一条消息最多回复五次")
	}
	body := struct {
		Content string `json:"content"`
		Type    int    `json:"msg_type"`
		ID      string `json:"msg_id"`
		Seq     int32  `json:"msg_seq"`
	}{text, 0, message.ID, seq}
	for attempt := 0; attempt < 2; attempt++ {
		auth, err := c.authorization(ctx)
		if err != nil {
			return err
		}
		err = requestJSON(ctx, c.http, http.MethodPost, c.apiBase+"/v2/users/"+url.PathEscape(c.creds.Owner)+"/messages", auth, body, nil)
		if attempt == 0 && isUnauthorized(err) {
			c.clearToken(auth)
			continue
		}
		return err
	}
	return nil
}

func validMessageID(id string) bool {
	return id != "" && len(id) <= 512 && !strings.ContainsAny(id, "\x00\r\n")
}

func officialGateway(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "wss" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	return strings.HasSuffix(strings.ToLower(u.Hostname()), ".qq.com")
}

type gatewaySession struct {
	id  string
	seq atomic.Int64
}

func (c *Client) Run(ctx context.Context, handle func(*Message)) {
	if err := c.creds.Validate(); err != nil {
		c.setStatus("error", err)
		return
	}
	defer c.setStatus("offline", nil)
	session := &gatewaySession{}
	seen := map[string]time.Time{}
	dispatch := func(message *Message) {
		if !validMessageID(message.ID) || message.Author.Bot || message.Author.OpenID != c.creds.Owner {
			return
		}
		now := time.Now()
		if expiry, ok := seen[message.ID]; ok && now.Before(expiry) {
			return
		}
		if len(seen) >= 1024 {
			var oldest string
			for id, expiry := range seen {
				if !now.Before(expiry) {
					delete(seen, id)
					continue
				}
				if oldest == "" || expiry.Before(seen[oldest]) {
					oldest = id
				}
			}
			if len(seen) >= 1024 {
				delete(seen, oldest)
			}
		}
		seen[message.ID] = now.Add(5 * time.Minute)
		handle(message)
	}
	delay := 2 * time.Second
	for ctx.Err() == nil {
		started := time.Now()
		err := c.connect(ctx, session, dispatch)
		if ctx.Err() != nil {
			return
		}
		c.setStatus("retrying", err)
		if time.Since(started) > time.Minute {
			delay = 2 * time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay = min(60*time.Second, 2*delay)
	}
}

type frame struct {
	Op   int             `json:"op"`
	Data json.RawMessage `json:"d"`
	Seq  *int64          `json:"s"`
	Kind string          `json:"t"`
}

func (c *Client) connect(ctx context.Context, session *gatewaySession, handle func(*Message)) error {
	auth, err := c.authorization(ctx)
	if err != nil {
		return err
	}
	var gateway struct {
		URL string `json:"url"`
	}
	if err := requestJSON(ctx, c.http, http.MethodGet, c.apiBase+"/gateway", auth, nil, &gateway); err != nil {
		if isUnauthorized(err) {
			c.clearToken(auth)
			session.id = ""
		}
		return err
	}
	if !c.allowGateway(gateway.URL) {
		return errors.New("QQ 返回了无效的网关地址")
	}
	conn, resp, err := c.dialer.DialContext(ctx, gateway.URL, nil)
	if err != nil {
		if resp != nil {
			_ = resp.Body.Close()
		}
		return errors.New("无法连接 QQ 消息网关")
	}
	defer conn.Close()
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()
	conn.SetReadLimit(256 << 10)
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	var hello frame
	if err := conn.ReadJSON(&hello); err != nil || hello.Op != 10 {
		return errors.New("QQ 消息网关未发送握手")
	}
	var data struct {
		IntervalMS int `json:"heartbeat_interval"`
	}
	if json.Unmarshal(hello.Data, &data) != nil || data.IntervalMS < 100 || data.IntervalMS > 120000 {
		return errors.New("QQ 网关心跳间隔无效")
	}
	interval := time.Duration(data.IntervalMS) * time.Millisecond
	write := func(op int, data any) error {
		_ = conn.SetWriteDeadline(time.Now().Add(8 * time.Second))
		return conn.WriteJSON(map[string]any{"op": op, "d": data})
	}
	var authErr error
	if session.id == "" {
		session.seq.Store(0)
		authErr = write(2, map[string]any{"token": auth, "intents": privateMessageIntent, "shard": [2]int{0, 1}})
	} else {
		authErr = write(6, map[string]any{"token": auth, "session_id": session.id, "seq": session.seq.Load()})
	}
	if authErr != nil {
		return errors.New("QQ 网关认证请求未发送")
	}
	heartbeatCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	heartbeatNow := make(chan struct{}, 1)
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-ticker.C:
			case <-heartbeatNow:
			}
			if err := write(1, session.seq.Load()); err != nil {
				_ = conn.Close()
				return
			}
		}
	}()
	defer func() { stop(); _ = conn.Close(); <-done }()
	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	ready := false
	for {
		var msg frame
		if err := conn.ReadJSON(&msg); err != nil {
			var closed *websocket.CloseError
			if errors.As(err, &closed) {
				switch closed.Code {
				case 4004, 4006, 4009, 4010, 4011, 4012, 4013, 4014, 4900, 4914, 4915:
					session.id = ""
				}
				if closed.Code == 4004 {
					c.clearToken(auth)
				}
				return fmt.Errorf("QQ 消息网关已关闭（%d）", closed.Code)
			}
			return errors.New("QQ 消息网关已断开")
		}
		if msg.Seq != nil {
			session.seq.Store(*msg.Seq)
		}
		switch msg.Op {
		case 0:
			switch msg.Kind {
			case "READY":
				var response struct {
					SessionID string `json:"session_id"`
				}
				if json.Unmarshal(msg.Data, &response) != nil || response.SessionID == "" {
					return errors.New("QQ 网关未返回会话标识")
				}
				session.id, ready = response.SessionID, true
				c.setStatus("connected", nil)
				_ = conn.SetReadDeadline(time.Now().Add(2*interval + 5*time.Second))
			case "RESUMED":
				ready = true
				c.setStatus("connected", nil)
				_ = conn.SetReadDeadline(time.Now().Add(2*interval + 5*time.Second))
			case "C2C_MESSAGE_CREATE":
				var message Message
				// A resumed gateway may replay events before sending RESUMED.
				if (ready || session.id != "") && json.Unmarshal(msg.Data, &message) == nil {
					handle(&message)
				}
			}
		case 1:
			select {
			case heartbeatNow <- struct{}{}:
			default:
			}
		case 7:
			return errors.New("QQ 网关要求重新连接")
		case 9:
			if string(msg.Data) != "true" {
				session.id = ""
			}
			return errors.New("QQ 网关会话失效，正在重新认证")
		case 11:
			if ready {
				_ = conn.SetReadDeadline(time.Now().Add(2*interval + 5*time.Second))
			}
		}
	}
}
